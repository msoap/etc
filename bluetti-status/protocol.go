package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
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
var optionalBlocks = []block{
	{regDCInVoltage, 1},
	{regACInVoltage, 1},
}

// Input voltages in 0.1 V, from bluetti-bt-lib, bluetti_bt_lib/devices.
const (
	regDCInVoltage = 1213
	regACInVoltage = 1314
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
func readRegisters(ctx context.Context, l link, encrypted bool) (map[uint16]uint16, error) {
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
	for _, b := range optionalBlocks {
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

func (c *client) handshake(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	for !c.session.ready() {
		if _, err := c.receive(ctx); err != nil {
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

type status struct {
	Model         string `json:"model"`
	SOCPercent    uint16 `json:"soc_percent"`
	BatteryStatus string `json:"battery_status"`
	DCInW         uint32 `json:"dc_in_w"`
	ACInW         uint32 `json:"ac_in_w"`
	// Voltages are nil when the station doesn't provide them.
	DCInV        *float64 `json:"dc_in_v,omitempty"`
	ACInV        *float64 `json:"ac_in_v,omitempty"`
	DCOutW       uint32   `json:"dc_out_w"`
	ACOutW       uint32   `json:"ac_out_w"`
	HoursToFull  float64  `json:"hours_to_full"`
	HoursToEmpty float64  `json:"hours_to_empty"`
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

var rawRegisters = []uint16{100, 101, 103, 104, 105}

func decode(regs map[uint16]uint16, hoursPerUnit float64) status {
	u32 := func(addr uint16) uint32 { // low word comes first
		return uint32(regs[addr]) | uint32(regs[addr+1])<<16
	}
	hours := func(addr uint16) float64 {
		return math.Round(float64(regs[addr])*hoursPerUnit*10) / 10
	}
	volts := func(addr uint16) *float64 {
		raw, ok := regs[addr]
		if !ok {
			return nil
		}
		v := float64(raw) / 10
		return &v
	}
	s := status{
		Model:         modelName(regs),
		SOCPercent:    regs[102],
		BatteryStatus: batteryStatus(regs[103]),
		DCInW:         u32(144),
		ACInW:         u32(146),
		DCInV:         volts(regDCInVoltage),
		ACInV:         volts(regACInVoltage),
		DCOutW:        u32(140),
		ACOutW:        u32(142),
		HoursToFull:   hours(104),
		HoursToEmpty:  hours(105),
		Raw:           make(map[uint16]uint16),
	}
	for _, r := range rawRegisters {
		s.Raw[r] = regs[r]
	}
	return s
}
