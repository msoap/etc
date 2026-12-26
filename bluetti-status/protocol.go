package main

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	handshakeTimeout = 20 * time.Second
	responseTimeout  = 5 * time.Second
)

// errNoChallenge means the station never started the encryption handshake,
// which is what an unencrypted station looks like.
var errNoChallenge = errors.New("the power station did not start the encryption handshake")

type block struct{ start, count uint16 }

// Blocks are short so that a response fits in one BLE notification (up to 20 bytes).
var blocks = []block{
	{100, 6}, // voltage, current, SOC, status, two time values
	{110, 6}, // model name
	{140, 4}, // DC output, AC output
	{144, 4}, // DC/PV input, AC input (grid)
}

// Not every station has these, so they are skipped when they can't be read.
// The better known ones come first, because reading stops when one gets no answer.
var optionalBlocks = []block{
	{regDCInVoltage, 2},  // voltage, current
	{regACInVoltage, 2},  // voltage, current
	{regACSwitch, 2},     // AC, DC
	{regChargingMode, 1}, // charging mode
	{regPack, 6},         // voltage, current, SOC, health, temperature, cycles
	{regPackItem, 7},     // unknown, then lowest and highest: cell voltage, its number, temperature
}

// Read in addition to optionalBlocks in the verbose mode.
var verboseBlocks = []block{
	{regGridFrequency, 1},
	{regACOutFrequency, 1},
	{regACOutVoltage, 1},
	{regDCEco, 6}, // DC, then AC: switch, hours, watts
	{regPowerLifting, 1},
	{regEnergy, 4},     // DC output, AC output
	{regEnergy + 4, 4}, // solar, grid
	alarmBlock,
	faultBlock,
}

// From bluetti-bt-lib, bluetti_bt_lib/devices. Voltages are in 0.1 V,
// currents in 0.1 A, frequencies in 0.1 Hz.
const (
	regDCInVoltage    = 1213
	regDCInCurrent    = 1214
	regGridFrequency  = 1300
	regACInVoltage    = 1314
	regACInCurrent    = 1315
	regACOutFrequency = 1500
	regACOutVoltage   = 1511
	regACSwitch       = 2011
	regDCSwitch       = 2012
	regDCEco          = 2014
	regACEco          = 2017
	regChargingMode   = 2020
	regPowerLifting   = 2021
)

// From voltkeeper, src/voltkeeper/core/devices/v2_base.py.
// Some stations count only the solar input here, the other totals stay at 0.
const regEnergy = 150 // 32-bit totals in 0.1 kWh

// From bluetti-bt-connect-lib, devices/ep2000.py and tests/ebox_status_test.py.
// voltkeeper has another layout here, which doesn't match real stations.
const (
	regPack       = 6003 // all packs together
	regPackHealth = 6006 // in percent
	regPackTemp   = 6007 // 0 on some stations
	regPackCycles = 6008 // only voltkeeper has this one, not confirmed
	// One pack. 6115 is the average temperature on EP2000, but not on portable stations.
	regPackItem = 6115
	// Not from the library: 6120 and 6121 look like the lowest and the highest temperature
	// on a real portable station (67 and 69, which is 27 and 29 °C).
	regPackMaxTemp = 6121
)

var (
	alarmBlock = block{126, 4}
	faultBlock = block{133, 6}
)

// link is the raw byte channel to the station.
type link interface {
	Write(p []byte) error
	Notifications() <-chan []byte
}

// modbusError is an error code sent by the station, such as for an unknown register.
type modbusError byte

func (e modbusError) Error() string {
	return fmt.Sprintf("the power station returned Modbus error %d", byte(e))
}

// readRegisters reads all blocks and returns register values by address.
// Registers of optional blocks that can't be read are missing from the result.
func readRegisters(ctx context.Context, l link, encrypted, verbose bool) (map[uint16]uint16, error) {
	c := client{link: l}
	if encrypted {
		c.session = newSession()
		if err := c.handshake(ctx); err != nil {
			return nil, err
		}
	}
	regs := make(map[uint16]uint16)
	read := func(b block) error {
		body, err := c.request(ctx, b)
		if err != nil {
			return fmt.Errorf("reading registers %d-%d: %w", b.start, b.start+b.count-1, err)
		}
		for i := range b.count {
			regs[b.start+i] = binary.BigEndian.Uint16(body[2*i:])
		}
		return nil
	}
	for _, b := range blocks {
		if err := read(b); err != nil {
			return nil, err
		}
	}
	optional := optionalBlocks
	if verbose {
		optional = slices.Concat(optionalBlocks, verboseBlocks)
	}
	for _, b := range optional {
		err := read(b)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// After anything but a clear refusal, stop: responses don't say which register
		// they are for, so a late one could be mistaken for the next block's.
		if _, refused := errors.AsType[modbusError](err); err != nil && !refused {
			break
		}
	}
	return regs, nil
}

type client struct {
	link    link
	session *session // nil when the connection is not encrypted
}

func (c *client) handshake(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, handshakeTimeout)
	defer cancel()
	for !c.session.ready() {
		if _, err := c.receive(ctx); err != nil {
			// When the overall time is up, it doesn't mean that the station is not encrypted.
			if parent.Err() != nil {
				return parent.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				if !c.session.started() {
					return errNoChallenge
				}
				return errors.New("the encryption handshake timed out")
			}
			return fmt.Errorf("encryption handshake: %w", err)
		}
	}
	return nil
}

// receive waits for one notification, answers handshake messages, and returns
// any decrypted payload.
func (c *client) receive(ctx context.Context) ([]byte, error) {
	var data []byte
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case data = <-c.link.Notifications():
	}
	if c.session == nil {
		return data, nil
	}
	plain, reply, err := c.session.receive(data)
	if err != nil {
		return nil, err
	}
	if reply != nil {
		if err := c.link.Write(reply); err != nil {
			return nil, err
		}
	}
	return plain, nil
}

func (c *client) request(ctx context.Context, b block) ([]byte, error) {
	c.discardStale()
	cmd := readCommand(b)
	if c.session != nil {
		var err error
		if cmd, err = c.session.encrypt(cmd); err != nil {
			return nil, err
		}
	}
	if err := c.link.Write(cmd); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, responseTimeout)
	defer cancel()
	var resp []byte
	for {
		data, err := c.receive(ctx)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("no response from the power station")
		}
		if err != nil {
			return nil, err
		}
		resp = append(resp, data...)
		body, done, err := parseResponse(resp, b)
		if done || err != nil {
			return body, err
		}
	}
}

// discardStale drops leftovers of an earlier response.
func (c *client) discardStale() {
	if c.session != nil {
		c.session.buf = nil
	}
	for {
		select {
		case <-c.link.Notifications():
		default:
			return
		}
	}
}

// readCommand builds a Modbus "read holding registers" request.
func readCommand(b block) []byte {
	cmd := []byte{1, 3}
	cmd = binary.BigEndian.AppendUint16(cmd, b.start)
	cmd = binary.BigEndian.AppendUint16(cmd, b.count)
	return binary.LittleEndian.AppendUint16(cmd, crc16(cmd))
}

// parseResponse extracts the register bytes. done is false while more data is needed.
func parseResponse(resp []byte, b block) (body []byte, done bool, err error) {
	if len(resp) < 3 {
		return nil, false, nil
	}
	if resp[0] == 1 && resp[1] == 0x83 {
		return nil, false, modbusError(resp[2])
	}
	size := 2 * int(b.count)
	if resp[0] != 1 || resp[1] != 3 || int(resp[2]) != size {
		return nil, false, fmt.Errorf("unexpected response % x", resp)
	}
	end := 3 + size
	if len(resp) < end+2 {
		return nil, false, nil
	}
	if binary.LittleEndian.Uint16(resp[end:]) != crc16(resp[:end]) {
		return nil, false, errors.New("response checksum mismatch")
	}
	return resp[3:end], true, nil
}

// crc16 is CRC-16/MODBUS.
func crc16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

const (
	batteryIdle        = "idle"
	batteryCharging    = "charging"
	batteryDischarging = "discharging"
	batteryFloating    = "floating" // full, kept topped up
	batteryUnknown     = "unknown"
)

// batteryStatus names the value of register 103.
// The values are from voltkeeper, src/voltkeeper/cli/status.py.
func batteryStatus(v uint16) string {
	names := []string{batteryIdle, batteryCharging, batteryDischarging, batteryFloating}
	if int(v) < len(names) {
		return names[v]
	}
	return batteryUnknown
}

// chargingMode names the value of register 2020.
func chargingMode(v uint16) string {
	switch v {
	case 0:
		return "standard"
	case 1:
		return "silent"
	case 2:
		return "turbo"
	case 4:
		return "custom"
	}
	return fmt.Sprintf("unknown (%d)", v)
}

// batteryVolts decodes register 100, which is in 0.01 V on some models and in 0.1 V on others.
// Batteries of portable stations have between 10 and 100 V, so the value tells which one it is.
func batteryVolts(raw uint16) float64 {
	if raw >= 1000 {
		return float64(raw) / 100
	}
	return float64(raw) / 10
}

// ecoMode is when an output turns itself off: after some hours below some power.
type ecoMode struct {
	On    bool   `json:"on"`
	Hours uint16 `json:"hours"`
	Watts uint16 `json:"watts"`
}

// energy has lifetime totals in kWh.
type energy struct {
	DCOut float64 `json:"dc_out"`
	ACOut float64 `json:"ac_out"`
	DCIn  float64 `json:"dc_in"`
	ACIn  float64 `json:"ac_in"`
}

// status has nil in the fields that were not read or that the station doesn't provide.
type status struct {
	Model         string   `json:"model"`
	SOCPercent    uint16   `json:"soc_percent"`
	BatteryStatus string   `json:"battery_status"`
	BatteryV      float64  `json:"battery_v"`
	BatteryA      float64  `json:"battery_a"`
	BatteryTempC  *int     `json:"battery_temp_c,omitempty"`
	HealthPercent uint16   `json:"battery_health_percent,omitempty"` // 0 when unknown
	BatteryCycles *uint16  `json:"battery_cycles,omitempty"`
	ChargingMode  string   `json:"charging_mode,omitempty"`
	DCInW         uint32   `json:"dc_in_w"`
	ACInW         uint32   `json:"ac_in_w"`
	DCInV         *float64 `json:"dc_in_v,omitempty"`
	ACInV         *float64 `json:"ac_in_v,omitempty"`
	DCInA         *float64 `json:"dc_in_a,omitempty"`
	ACInA         *float64 `json:"ac_in_a,omitempty"`
	DCOutW        uint32   `json:"dc_out_w"`
	ACOutW        uint32   `json:"ac_out_w"`
	DCOutOn       *bool    `json:"dc_out_on,omitempty"`
	ACOutOn       *bool    `json:"ac_out_on,omitempty"`
	HoursToFull   float64  `json:"hours_to_full"`
	HoursToEmpty  float64  `json:"hours_to_empty"`

	// Read only in the verbose mode.
	ACInHz       *float64 `json:"ac_in_hz,omitempty"`
	ACOutV       *float64 `json:"ac_out_v,omitempty"`
	ACOutHz      *float64 `json:"ac_out_hz,omitempty"`
	DCEco        *ecoMode `json:"dc_eco,omitempty"`
	ACEco        *ecoMode `json:"ac_eco,omitempty"`
	PowerLifting *bool    `json:"power_lifting,omitempty"`
	EnergyKWh    *energy  `json:"energy_kwh,omitempty"`
	Alarms       []string `json:"alarms,omitzero"` // empty when there are none
	Faults       []string `json:"faults,omitzero"`

	// Raw register values, to help with stations that decode differently.
	Raw map[uint16]uint16 `json:"raw"`
}

// modelName decodes the ASCII name in registers 110-115, two characters each, low byte first.
func modelName(regs map[uint16]uint16) string {
	var name []byte
	for addr := uint16(110); addr < 116; addr++ {
		for _, c := range []byte{byte(regs[addr]), byte(regs[addr] >> 8)} {
			if c > ' ' && c <= '~' {
				name = append(name, c)
			}
		}
	}
	return string(name)
}

var rawRegisters = []uint16{
	100, 101, 103, 104, 105,
	6003, 6004, 6005, 6006, 6007, 6008,
	6115, 6116, 6117, 6118, 6119, 6120, 6121,
}

func decode(regs map[uint16]uint16, hoursPerUnit float64) status {
	u32 := func(addr uint16) uint32 { // low word comes first
		return uint32(regs[addr]) | uint32(regs[addr+1])<<16
	}
	hours := func(addr uint16) float64 {
		return math.Round(float64(regs[addr])*hoursPerUnit*10) / 10
	}
	has := func(addr uint16) bool {
		_, ok := regs[addr]
		return ok
	}
	tenths := func(addr uint16) *float64 {
		if !has(addr) {
			return nil
		}
		return new(float64(regs[addr]) / 10)
	}
	on := func(addr uint16) *bool {
		if !has(addr) {
			return nil
		}
		return new(regs[addr] != 0)
	}
	// Temperatures are shifted by 40 °C, 0 means that there is no sensor.
	celsius := func(addr uint16) *int {
		if regs[addr] == 0 {
			return nil
		}
		return new(int(regs[addr]) - 40)
	}
	eco := func(addr uint16) *ecoMode {
		if !has(addr) {
			return nil
		}
		return &ecoMode{On: regs[addr] != 0, Hours: regs[addr+1], Watts: regs[addr+2]}
	}
	kWh := func(addr uint16) float64 { return float64(u32(addr)) / 10 }

	s := status{
		Model:         modelName(regs),
		SOCPercent:    regs[102],
		BatteryStatus: batteryStatus(regs[103]),
		BatteryV:      batteryVolts(regs[100]),
		// voltkeeper has 0.01 A here, but captures from EL100V2 and EP2000 fit 0.1 A better.
		BatteryA:     float64(int16(regs[101])) / 10,
		BatteryTempC: cmp.Or(celsius(regPackTemp), celsius(regPackMaxTemp)),
		DCInW:        u32(144),
		ACInW:        u32(146),
		DCInV:        tenths(regDCInVoltage),
		ACInV:        tenths(regACInVoltage),
		DCInA:        tenths(regDCInCurrent),
		ACInA:        tenths(regACInCurrent),
		DCOutW:       u32(140),
		ACOutW:       u32(142),
		DCOutOn:      on(regDCSwitch),
		ACOutOn:      on(regACSwitch),
		HoursToFull:  hours(104),
		HoursToEmpty: hours(105),
		ACInHz:       tenths(regGridFrequency),
		ACOutV:       tenths(regACOutVoltage),
		ACOutHz:      tenths(regACOutFrequency),
		DCEco:        eco(regDCEco),
		ACEco:        eco(regACEco),
		PowerLifting: on(regPowerLifting),
		Alarms:       decodeBits(regs, alarmBlock, alarmNames),
		Faults:       decodeBits(regs, faultBlock, faultNames),
		Raw:          make(map[uint16]uint16),
	}
	s.HealthPercent = regs[regPackHealth]
	if has(regPackCycles) {
		s.BatteryCycles = new(regs[regPackCycles])
	}
	if has(regChargingMode) {
		s.ChargingMode = chargingMode(regs[regChargingMode])
	}
	if has(regEnergy) && has(regEnergy+4) {
		s.EnergyKWh = &energy{
			DCOut: kWh(regEnergy),
			ACOut: kWh(regEnergy + 2),
			DCIn:  kWh(regEnergy + 4),
			ACIn:  kWh(regEnergy + 6),
		}
	}
	for _, r := range rawRegisters {
		if has(r) {
			s.Raw[r] = regs[r]
		}
	}
	return s
}
