package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

// Protocol of JBD (Jiabaida, also sold as XiaoXiang) battery management boards.
//
//	request:  DD A5 <command> 00 <checksum, 2 bytes> 77
//	response: DD <command> <status> <length> <data> <checksum, 2 bytes> 77
//
// Numbers are big-endian. The checksum is the negated sum of the bytes from the
// third one up to the end of the data. Only read requests (A5) are ever sent.
const (
	frameStart  = 0xDD
	frameRead   = 0xA5
	frameEnd    = 0x77
	frameExtra  = 7 // bytes in a frame besides the data
	frameHeader = 4 // bytes before the data

	cmdInfo  = 0x03
	cmdCells = 0x04
	cmdName  = 0x05

	infoSize = 23 // fixed part of the cmdInfo data, before the temperatures
)

const (
	replyTimeout    = 2 * time.Second
	commandAttempts = 3 // a sleeping board can ignore the first request
)

// link is a connection to the board.
type link interface {
	Write([]byte) error
	Notifications() <-chan []byte
}

// protectionNames are the bits of the protection status, lowest first.
var protectionNames = []string{
	"Cell overvoltage",
	"Cell undervoltage",
	"Pack overvoltage",
	"Pack undervoltage",
	"Charge over temperature",
	"Charge low temperature",
	"Discharge over temperature",
	"Discharge low temperature",
	"Charge overcurrent",
	"Discharge overcurrent",
	"Short circuit",
	"Measurement chip error",
	"MOS locked by software",
}

type status struct {
	Hardware     string    `json:"hardware,omitempty"`
	Software     string    `json:"software"`
	Produced     string    `json:"produced,omitempty"`
	SOCPercent   int       `json:"soc_percent"`
	RemainingAh  float64   `json:"remaining_ah"`
	NominalAh    float64   `json:"nominal_ah"`
	Cycles       int       `json:"cycles"`
	ChargeMOS    bool      `json:"charge_mos"`
	DischargeMOS bool      `json:"discharge_mos"`
	Voltage      float64   `json:"voltage_v"`
	Current      float64   `json:"current_a"` // positive when charging
	Power        float64   `json:"power_w"`
	CellHigh     float64   `json:"cell_high_v"`
	CellLow      float64   `json:"cell_low_v"`
	CellDiff     float64   `json:"cell_diff_v"`
	Cells        []float64 `json:"cells_v"`
	Balancing    []int     `json:"balancing_cells"` // numbered from 1
	Temperatures []float64 `json:"temperatures_c"`
	Protections  []string  `json:"protections"`
}

func checksum(p []byte) uint16 {
	var sum uint16
	for _, b := range p {
		sum += uint16(b)
	}
	return -sum
}

func readRequest(cmd byte) []byte {
	p := []byte{frameStart, frameRead, cmd, 0}
	p = binary.BigEndian.AppendUint16(p, checksum(p[2:]))
	return append(p, frameEnd)
}

// parseResponse looks for a valid response to cmd in the bytes received so far.
// ok is false when there is none yet.
func parseResponse(buf []byte, cmd byte) (data []byte, ok bool, err error) {
	for start := range buf {
		p := buf[start:]
		if len(p) < frameExtra || p[0] != frameStart || p[1] != cmd {
			continue
		}
		size := int(p[3])
		if len(p) < size+frameExtra || p[size+frameExtra-1] != frameEnd {
			continue
		}
		end := frameHeader + size
		if binary.BigEndian.Uint16(p[end:]) != checksum(p[2:end]) {
			continue
		}
		if p[2] != 0 {
			return nil, true, fmt.Errorf("the battery refused command %#02x (status %#02x)", cmd, p[2])
		}
		return p[frameHeader:end], true, nil
	}
	return nil, false, nil
}

var errNoReply = errors.New("the battery did not answer")

// request sends a read command and waits for its data. trace, if set, gets the raw bytes.
func request(ctx context.Context, l link, cmd byte, trace func(direction string, p []byte)) ([]byte, error) {
	for range commandAttempts {
		drain(l.Notifications())
		req := readRequest(cmd)
		if trace != nil {
			trace(">", req)
		}
		if err := l.Write(req); err != nil {
			return nil, fmt.Errorf("sending command %#02x: %w", cmd, err)
		}
		data, err := receive(ctx, l, cmd, trace)
		if !errors.Is(err, errNoReply) {
			return data, err
		}
	}
	return nil, fmt.Errorf("command %#02x: %w", cmd, errNoReply)
}

func receive(ctx context.Context, l link, cmd byte, trace func(string, []byte)) ([]byte, error) {
	timeout := time.After(replyTimeout)
	var buf []byte
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout:
			return nil, errNoReply
		case p := <-l.Notifications():
			if trace != nil {
				trace("<", p)
			}
			buf = append(buf, p...)
			if data, ok, err := parseResponse(buf, cmd); ok {
				return data, err
			}
		}
	}
}

// drain drops late answers to earlier requests.
func drain(ch <-chan []byte) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func readStatus(ctx context.Context, l link, trace func(string, []byte)) (status, error) {
	info, err := request(ctx, l, cmdInfo, trace)
	if err != nil {
		return status{}, err
	}
	cells, err := request(ctx, l, cmdCells, trace)
	if err != nil {
		return status{}, err
	}
	// The name is only informational, so the status is still useful without it.
	name, _ := request(ctx, l, cmdName, trace)
	if ctx.Err() != nil {
		return status{}, ctx.Err()
	}
	return decode(info, cells, name)
}

func decode(info, cells, name []byte) (status, error) {
	if len(info) < infoSize {
		return status{}, fmt.Errorf("the status is too short: %d bytes", len(info))
	}
	if len(cells) == 0 || len(cells)%2 != 0 {
		return status{}, fmt.Errorf("unexpected size of the cell voltages: %d bytes", len(cells))
	}
	u16 := func(offset int) uint16 { return binary.BigEndian.Uint16(info[offset:]) }

	centivolts, centiamps := int(u16(0)), int(int16(u16(2)))
	s := status{
		Hardware:     string(bytes.Trim(name, "\x00 ")),
		Software:     fmt.Sprintf("%d.%d", info[18]>>4, info[18]&0xF),
		Produced:     productionDate(u16(10)),
		SOCPercent:   int(info[19]),
		RemainingAh:  float64(u16(4)) / 100,
		NominalAh:    float64(u16(6)) / 100,
		Cycles:       int(u16(8)),
		ChargeMOS:    info[20]&1 != 0,
		DischargeMOS: info[20]&2 != 0,
		Voltage:      float64(centivolts) / 100,
		Current:      float64(centiamps) / 100,
		Power:        float64(centivolts*centiamps/1000) / 10, // whole tenths of a watt, never -0
		Balancing:    []int{},
		Temperatures: []float64{},
		Protections:  []string{},
	}

	low, high := uint16(math.MaxUint16), uint16(0)
	for i := 0; i < len(cells); i += 2 {
		mv := binary.BigEndian.Uint16(cells[i:])
		low, high = min(low, mv), max(high, mv)
		s.Cells = append(s.Cells, float64(mv)/1000)
	}
	s.CellLow, s.CellHigh, s.CellDiff = float64(low)/1000, float64(high)/1000, float64(high-low)/1000

	// Cells 1-16 are in the first register, 17-32 in the second.
	balance := uint32(u16(14))<<16 | uint32(u16(12))
	for i := range 32 {
		if balance>>i&1 != 0 {
			s.Balancing = append(s.Balancing, i+1)
		}
	}
	for bit := range 16 {
		if u16(16)>>bit&1 == 0 {
			continue
		}
		name := fmt.Sprintf("Unknown (bit %d)", bit)
		if bit < len(protectionNames) {
			name = protectionNames[bit]
		}
		s.Protections = append(s.Protections, name)
	}

	count := int(info[22])
	if len(info) < infoSize+2*count {
		return status{}, fmt.Errorf("the status is too short for %d temperatures: %d bytes", count, len(info))
	}
	for i := range count {
		// Sent in 0.1 K.
		s.Temperatures = append(s.Temperatures, float64(int(u16(infoSize+2*i))-2731)/10)
	}
	return s, nil
}

// productionDate unpacks 7 bits of year since 2000, 4 of month and 5 of day.
func productionDate(v uint16) string {
	year, month, day := 2000+int(v>>9), int(v>>5&0xF), int(v&0x1F)
	if month < 1 || month > 12 || day < 1 {
		return "" // not set
	}
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
}
