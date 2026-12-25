package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// fakeBattery answers read requests, 20 bytes per notification.
type fakeBattery struct {
	out     chan []byte
	replies map[byte][]byte // data by command; no answer when missing
	ignore  int             // number of requests to ignore first
	status  byte
}

func (f *fakeBattery) Notifications() <-chan []byte { return f.out }

func (f *fakeBattery) Write(p []byte) error {
	if f.ignore > 0 {
		f.ignore--
		return nil
	}
	data, ok := f.replies[p[2]]
	if !ok {
		return nil
	}
	for part := range slices.Chunk(response(p[2], f.status, data), 20) {
		f.out <- part
	}
	return nil
}

func response(cmd, status byte, data []byte) []byte {
	p := append([]byte{frameStart, cmd, status, byte(len(data))}, data...)
	p = binary.BigEndian.AppendUint16(p, checksum(p[2:]))
	return append(p, frameEnd)
}

func words(values ...uint16) []byte {
	var p []byte
	for _, v := range values {
		p = binary.BigEndian.AppendUint16(p, v)
	}
	return p
}

// newFakeBattery has a 13-cell pack with three temperature sensors.
func newFakeBattery(current int16) *fakeBattery {
	info := words(4810, uint16(current), 780, 1300, 42, 24<<9|5<<5|17, 1<<2, 0, 1<<1|1<<13, 0)
	info = append(info[:18], 0x21, 60, 1, 13, 3)
	info = append(info, words(2931, 2931, 2941)...)
	return &fakeBattery{out: make(chan []byte, 64), replies: map[byte][]byte{
		cmdInfo:  info,
		cmdCells: words(3700, 3705, 3700, 3701, 3700, 3700, 3701, 3700, 3700, 3700, 3700, 3700, 3695),
		cmdName:  []byte("JBD-TEST"),
	}}
}

func TestReadRequest(t *testing.T) {
	want := []byte{0xDD, 0xA5, 0x03, 0x00, 0xFF, 0xFD, 0x77}
	if got := readRequest(cmdInfo); !bytes.Equal(got, want) {
		t.Errorf("got % x, want % x", got, want)
	}
}

func TestReadStatus(t *testing.T) {
	const want = `{"hardware":"JBD-TEST","software":"2.1","produced":"2024-05-17","soc_percent":60,"remaining_ah":7.8,"nominal_ah":13,"cycles":42,` +
		`"charge_mos":true,"discharge_mos":false,"voltage_v":48.1,"current_a":-1.5,"power_w":-72.1,` +
		`"cell_high_v":3.705,"cell_low_v":3.695,"cell_diff_v":0.01,` +
		`"cells_v":[3.7,3.705,3.7,3.701,3.7,3.7,3.701,3.7,3.7,3.7,3.7,3.7,3.695],"balancing_cells":[3],` +
		`"temperatures_c":[20,20,21],` +
		`"protections":["Cell undervoltage","Unknown (bit 13)"]}`
	synctest.Test(t, func(t *testing.T) {
		f := newFakeBattery(-150)
		f.ignore = 1 // a sleeping board
		s, err := readStatus(t.Context(), f, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(s); string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
		out := render(s, false)
		t.Log("\n" + out)
		if !strings.Contains(out, "discharging") {
			t.Error("want the battery to be discharging")
		}
	})
}

func TestReadStatusErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeBattery(0)
		delete(f.replies, cmdName)
		if s, err := readStatus(t.Context(), f, nil); err != nil || s.Hardware != "" {
			t.Errorf("without a name: got %q, %v", s.Hardware, err)
		}
		delete(f.replies, cmdCells)
		if _, err := readStatus(t.Context(), f, nil); !errors.Is(err, errNoReply) {
			t.Errorf("no cells: got %v", err)
		}
		f = newFakeBattery(0)
		f.status = 0x80
		if _, err := readStatus(t.Context(), f, nil); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("refused: got %v", err)
		}
		f = newFakeBattery(0)
		f.replies[cmdInfo] = f.replies[cmdInfo][:infoSize+2]
		if _, err := readStatus(t.Context(), f, nil); err == nil {
			t.Error("missing temperatures: want an error")
		}
	})
}

func TestParseResponse(t *testing.T) {
	good := response(cmdCells, 0, []byte{0xDD, 0x04, 0x77})
	broken := bytes.Clone(good)
	broken[4]++
	for name, tc := range map[string]struct {
		buf  []byte
		want bool
	}{
		"complete":         {good, true},
		"after other data": {append([]byte{1, 0xDD, 4}, good...), true},
		"after broken":     {append(bytes.Clone(broken), good...), true},
		"incomplete":       {good[:len(good)-1], false},
		"broken":           {broken, false},
		"another command":  {response(cmdInfo, 0, []byte{1}), false},
	} {
		data, ok, err := parseResponse(tc.buf, cmdCells)
		if err != nil || ok != tc.want || ok && !bytes.Equal(data, []byte{0xDD, 0x04, 0x77}) {
			t.Errorf("%s: got % x, %v, %v", name, data, ok, err)
		}
	}
}

// TestDecodeFrame decodes a complete raw response, with made-up values and
// extra data after the temperatures, as some boards send.
func TestDecodeFrame(t *testing.T) {
	raw, err := hex.DecodeString("dd03002412ca0000025803e8002a282100000000" +
		"0000213c020d020b730b7d00000003e802580000fa8f77")
	if err != nil {
		t.Fatal(err)
	}
	info, ok, err := parseResponse(raw, cmdInfo)
	if !ok || err != nil {
		t.Fatalf("got %v, %v", ok, err)
	}
	s, err := decode(info, words(3700, 3695), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Voltage != 48.1 || s.SOCPercent != 60 || s.RemainingAh != 6 || s.NominalAh != 10 || s.Produced != "2020-01-01" ||
		s.ChargeMOS || !s.DischargeMOS || !slices.Equal(s.Temperatures, []float64{20, 21}) {
		t.Errorf("got %+v", s)
	}
}
