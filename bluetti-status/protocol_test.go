package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// fakeStation plays the station's side of the protocol.
type fakeStation struct {
	t         *testing.T
	out       chan []byte
	regs      map[uint16]uint16
	refuse    uint16 // register answered with a Modbus error
	ignore    uint16 // register that gets no answer
	encrypted bool
	signer    *ecdsa.PrivateKey
	key       *ecdh.PrivateKey
	s         session // the station's view of the keys
}

func newFakeStation(t *testing.T, encrypted bool) *fakeStation {
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeStation{t: t, out: make(chan []byte, 64), encrypted: encrypted, signer: signer,
		regs: map[uint16]uint16{100: 520, 101: 12, 102: 87, 103: 1, 104: 15, 105: 123,
			110: 0x4341, 111: 0x3831, 112: 0x0030, // "AC180"
			140: 5, 142: 0x1170, 143: 1, 144: 200, 146: 950,
			1213: 245, 1214: 82, 1314: 2301, 1315: 41,
			2011: 1, 2012: 0, 2020: 2,
			6003: 5200, 6004: 12, 6005: 87, 6006: 98, 6007: 0, 6008: 34,
			6115: 218, 6116: 3249, 6117: 3251, 6118: 1, 6119: 1, 6120: 61, 6121: 63,
			// Verbose mode only.
			1300: 500, 1500: 499, 1511: 2298,
			2014: 1, 2015: 4, 2016: 6, 2017: 0, 2018: 2, 2019: 10, 2021: 1,
			150: 131, 152: 307, 154: 1, 155: 1, 156: 579,
			126: 1 << 14, 129: 1 << 3, 137: 1 << 5}}
	if encrypted {
		challenge := []byte{1, 2, 3, 4}
		f.s.answerChallenge(challenge)
		f.out <- handshakeMessage(msgChallenge, challenge)
	}
	return f
}

func (f *fakeStation) Notifications() <-chan []byte { return f.out }

// send splits data into 20-byte notifications.
func (f *fakeStation) send(msg []byte) {
	if f.encrypted {
		var err error
		if msg, err = f.s.encrypt(msg); err != nil {
			f.t.Fatal(err)
		}
	}
	for len(msg) > 0 {
		n := min(20, len(msg))
		f.out <- msg[:n]
		msg = msg[n:]
	}
}

func (f *fakeStation) sign(pubkey []byte) []byte {
	r, s, err := ecdsa.Sign(rand.Reader, f.signer, f.s.digest(pubkey))
	if err != nil {
		f.t.Fatal(err)
	}
	return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
}

func (f *fakeStation) Write(p []byte) error {
	if !f.encrypted {
		f.answer(p)
		return nil
	}
	if f.key == nil {
		if want := handshakeMessage(msgChallengeResponse, f.s.tempIV[8:12]); !bytes.Equal(p, want) {
			f.t.Errorf("challenge response % x, want % x", p, want)
		}
		f.key, _ = ecdh.P256().GenerateKey(rand.Reader)
		f.out <- handshakeMessage(msgChallengeAccepted, []byte{0})
		pub := f.key.PublicKey().Bytes()[1:]
		f.send(handshakeMessage(msgPeerPubkey, append(pub, f.sign(pub)...)))
		return nil
	}
	if !f.s.ready() {
		// Reuse the session's own checks, with the client's well-known key as the verifier.
		signer, _ := ecdsa.ParseRawPrivateKey(elliptic.P256(), signingKey)
		f.s.stationKey, _ = signer.PublicKey.Bytes()
		msg := f.decrypt(p)
		if msg[2] != msgLocalPubkey {
			f.t.Fatalf("got handshake message %d, want the client's key", msg[2])
		}
		if _, err := f.s.exchangeKeys(msg[4 : len(msg)-2]); err != nil {
			f.t.Fatal(err)
		}
		f.send(handshakeMessage(msgPubkeyAccepted, []byte{0}))
		f.s.privateKey = f.key
		if err := f.s.finish([]byte{0}); err != nil {
			f.t.Fatal(err)
		}
		return nil
	}
	f.answer(f.decrypt(p))
	return nil
}

// decrypt hides the handshake magic from the session so that it returns the raw message.
func (f *fakeStation) decrypt(p []byte) []byte {
	saved := handshakeMagic
	handshakeMagic = []byte("\xff\xff\xff")
	defer func() { handshakeMagic = saved }()
	plain, _, err := f.s.receive(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return plain
}

func (f *fakeStation) answer(cmd []byte) {
	start, count := binary.BigEndian.Uint16(cmd[2:]), binary.BigEndian.Uint16(cmd[4:])
	switch start {
	case f.refuse:
		resp := []byte{1, 0x83, 2}
		f.send(binary.LittleEndian.AppendUint16(resp, crc16(resp)))
		return
	case f.ignore:
		return
	}
	resp := []byte{1, 3, byte(2 * count)}
	for i := range count {
		resp = binary.BigEndian.AppendUint16(resp, f.regs[start+i])
	}
	f.send(binary.LittleEndian.AppendUint16(resp, crc16(resp)))
}

func readFrom(t *testing.T, f *fakeStation, encrypted, verbose bool) (map[uint16]uint16, error) {
	saved := stationKey
	stationKey, _ = f.signer.PublicKey.Bytes()
	defer func() { stationKey = saved }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return readRegisters(ctx, f, encrypted, verbose)
}

func TestRead(t *testing.T) {
	const (
		common = `{"model":"AC180","soc_percent":87,"battery_status":"charging","battery_v":52,"battery_a":1.2,"battery_temp_c":23,"battery_health_percent":98,"battery_cycles":34,"charging_mode":"turbo",` +
			`"dc_in_w":200,"ac_in_w":950,"dc_in_v":24.5,"ac_in_v":230.1,"dc_in_a":8.2,"ac_in_a":4.1,"dc_out_w":5,"ac_out_w":70000,"dc_out_on":false,"ac_out_on":true,` +
			`"hours_to_full":1.5,"hours_to_empty":12.3,`
		extra = `"ac_in_hz":50,"ac_out_v":229.8,"ac_out_hz":49.9,"dc_eco":{"on":true,"hours":4,"watts":6},"ac_eco":{"on":false,"hours":2,"watts":10},"power_lifting":true,` +
			`"energy_kwh":{"dc_out":13.1,"ac_out":30.7,"dc_in":6553.7,"ac_in":57.9},` +
			`"alarms":["Grid not connected","Unknown (register 129, bit 3)"],"faults":["BMS communication failure"],`
		raw = `"raw":{"100":520,"101":12,"103":1,"104":15,"105":123,` +
			`"6003":5200,"6004":12,"6005":87,"6006":98,"6007":0,"6008":34,` +
			`"6115":218,"6116":3249,"6117":3251,"6118":1,"6119":1,"6120":61,"6121":63}}`

		normal = common + raw
		full   = common + extra + raw
	)
	for name, tc := range map[string]struct {
		encrypted, verbose bool
		want               string
	}{
		"plain":             {want: normal},
		"encrypted":         {encrypted: true, want: normal},
		"plain verbose":     {verbose: true, want: full},
		"encrypted verbose": {encrypted: true, verbose: true, want: full},
	} {
		t.Run(name, func(t *testing.T) {
			regs, err := readFrom(t, newFakeStation(t, tc.encrypted), tc.encrypted, tc.verbose)
			if err != nil {
				t.Fatal(err)
			}
			s := decode(regs, 0.1)
			t.Log("\n" + render(s, tc.verbose, false))
			got, _ := json.Marshal(s)
			if string(got) != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestBatteryScaleAndSign(t *testing.T) {
	for raw, want := range map[uint16]float64{265: 26.5, 2730: 27.3, 5350: 53.5, 535: 53.5} {
		if got := batteryVolts(raw); got != want {
			t.Errorf("batteryVolts(%d) = %v, want %v", raw, got, want)
		}
	}
	if got := decode(map[uint16]uint16{101: 0xFFF6}, 0.1).BatteryA; got != -1 {
		t.Errorf("current %v, want -1", got)
	}
}

func TestBatteryTemperature(t *testing.T) {
	for name, tc := range map[string]struct {
		average, highest uint16
		want             string
	}{
		"average": {average: 66, want: "26 °C"},
		"highest": {highest: 69, want: "29 °C"},
		"both":    {average: 66, highest: 69, want: "26 °C"},
		"none":    {},
	} {
		out := render(decode(map[uint16]uint16{regPackTemp: tc.average, regPackMaxTemp: tc.highest}, 0.1), false, false)
		if strings.Contains(out, "Temperature") != (tc.want != "") || !strings.Contains(out, tc.want) {
			t.Errorf("%s: want %q in:\n%s", name, tc.want, out)
		}
	}
}

func TestInputDetailsOnlyWhenActive(t *testing.T) {
	for _, watts := range []uint16{0, 100} {
		out := render(decode(map[uint16]uint16{144: watts, 146: watts, regDCInCurrent: 12, regACInCurrent: 34, regGridFrequency: 500}, 0.1), true, false)
		for _, detail := range []string{" 1.2 A", " 3.4 A", "50.0 Hz"} {
			if strings.Contains(out, detail) != (watts > 0) {
				t.Errorf("%d W, %q shown when it should not be, or missing:\n%s", watts, detail, out)
			}
		}
	}
}

func TestHidesZeroEnergy(t *testing.T) {
	regs := map[uint16]uint16{regEnergy: 0, regEnergy + 4: 18}
	out := render(decode(regs, 0.1), true, false)
	if !regexp.MustCompile(`(?m)^  Energy   From solar +1\.8 kWh$`).MatchString(out) || strings.Count(out, "kWh") != 1 {
		t.Errorf("want only the solar total:\n%s", out)
	}
	regs[regEnergy+4] = 0
	if out := render(decode(regs, 0.1), true, false); strings.Contains(out, "Energy") {
		t.Errorf("want no energy section:\n%s", out)
	}
}

func TestNoAlarms(t *testing.T) {
	regs := map[uint16]uint16{alarmBlock.start: 0, faultBlock.start: 0}
	if out := render(decode(regs, 0.1), true, false); strings.Count(out, "none\n") != 2 {
		t.Errorf("want no alarms and no faults:\n%s", out)
	}
	if out := render(decode(nil, 0.1), true, false); strings.Contains(out, "Alarms") || strings.Contains(out, "Faults") {
		t.Errorf("alarms shown without being read:\n%s", out)
	}
}

func TestSkipsMissingVoltages(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse, ignore uint16
		dc, ac         bool // voltages expected in the result
	}{
		"DC refused":   {refuse: regDCInVoltage, ac: true},
		"AC refused":   {refuse: regACInVoltage, dc: true},
		"DC no answer": {ignore: regDCInVoltage}, // AC is not tried after a timeout
		"AC no answer": {ignore: regACInVoltage, dc: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeStation(t, false)
				f.refuse, f.ignore = tc.refuse, tc.ignore
				regs, err := readRegisters(t.Context(), f, false, false)
				if err != nil {
					t.Fatal(err)
				}
				s := decode(regs, 0.1)
				if s.SOCPercent != 87 || (s.DCInV != nil) != tc.dc || (s.ACInV != nil) != tc.ac {
					t.Errorf("got %+v", s)
				}
				out, _ := json.Marshal(s)
				if bytes.Contains(out, []byte("dc_in_v")) != tc.dc || bytes.Contains(out, []byte("ac_in_v")) != tc.ac {
					t.Errorf("got %s", out)
				}
			})
		})
	}

	f := newFakeStation(t, false)
	f.refuse = 144
	if _, err := readRegisters(t.Context(), f, false, false); err == nil {
		t.Error("no error when a required register is refused")
	}
}

func TestRejectsUntrustedStation(t *testing.T) {
	f := newFakeStation(t, true)
	if _, err := readRegisters(t.Context(), f, true, false); err == nil {
		t.Error("accepted a key that was not signed by the station's key")
	}
}

func TestParseResponseErrors(t *testing.T) {
	b := block{100, 1}
	for name, resp := range map[string][]byte{
		"modbus error": {1, 0x83, 2, 0, 0},
		"wrong length": {1, 3, 4, 0, 0, 0, 0},
		"bad checksum": {1, 3, 2, 0, 87, 0, 0},
	} {
		if _, done, err := parseResponse(resp, b); err == nil || done {
			t.Errorf("%s: no error", name)
		}
	}
	if _, done, err := parseResponse([]byte{1, 3, 2, 0}, b); done || err != nil {
		t.Errorf("incomplete response: done=%v err=%v", done, err)
	}
}

func TestReadOptionsAfterAddress(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no default address
	t.Setenv(addressKey, "")
	opts, err := parseReadOptions([]string{"ABC", "-watch", "30", "-json", "-verbose"})
	if err != nil || opts.address != "ABC" || opts.watch != 30*time.Second || !opts.json || !opts.verbose || len(opts.modes) != 2 {
		t.Errorf("got %+v, %v", opts, err)
	}
	for _, args := range [][]string{{}, {"a", "b"}, {"a", "-watch", "-1"}, {"a", "-encryption", "x"}} {
		if _, err := parseReadOptions(args); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}

func TestRawRegistersOnlyWhenVerbose(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		if err := show(&out, decode(map[uint16]uint16{100: 520}, 0.1), readOptions{verbose: verbose}); err != nil {
			t.Fatal(err)
		}
		if got := bytes.Contains(out.Bytes(), []byte("Register 100")); got != verbose {
			t.Errorf("verbose=%v: raw registers shown=%v", verbose, got)
		}
	}
}

func TestTimeDependsOnBatteryStatus(t *testing.T) {
	for reg, want := range map[uint16]struct {
		status      string
		full, empty bool
	}{
		0: {status: "idle"},
		1: {status: "charging", full: true},
		2: {status: "discharging", empty: true},
		3: {status: "floating"},
		9: {status: "unknown", full: true, empty: true},
	} {
		out := render(decode(map[uint16]uint16{103: reg}, 0.1), false, false)
		if !strings.Contains(out, "  "+want.status+"\n") ||
			strings.Contains(out, "To full") != want.full || strings.Contains(out, "To empty") != want.empty {
			t.Errorf("register 103 = %d, want %+v, got:\n%s", reg, want, out)
		}
	}
}

func TestHidesVoltageNoise(t *testing.T) {
	for reg, want := range map[uint16]struct{ text, json string }{
		2: {"  0.0 V", `"dc_in_v":0.2,`},
		4: {"  0.0 V", `"dc_in_v":0.4,`},
		5: {"  0.5 V", `"dc_in_v":0.5,`},
	} {
		s := decode(map[uint16]uint16{regDCInVoltage: reg}, 0.1)
		if out := render(s, false, false); !strings.Contains(out, want.text) {
			t.Errorf("register %d: want %q in:\n%s", reg, want.text, out)
		}
		if out, _ := json.Marshal(s); !strings.Contains(string(out), want.json) {
			t.Errorf("register %d: want %s in %s", reg, want.json, out)
		}
	}
}

func TestRenderAlignsColumns(t *testing.T) {
	volts := 230.1
	s := status{Model: "AC180", SOCPercent: 87, BatteryStatus: batteryUnknown, ACInW: 950, ACInV: &volts, DCOutW: 5, HoursToFull: 1.5, HoursToEmpty: 12.3}
	plain := render(s, true, false)
	t.Log(plain)

	title, table, _ := strings.Cut(plain, "\n")
	if title != "  Bluetti AC180" {
		t.Errorf("first line %q", title)
	}
	battery, table, _ := strings.Cut(strings.TrimPrefix(table, "\n"), "\n")
	if want := "  Battery   87 %  █████████████████░░░  unknown"; battery != want {
		t.Errorf("battery row %q, want %q", battery, want)
	}
	units := 0
	for line := range strings.Lines(table) {
		// The value column ends at the same place in every row.
		r := []rune(strings.TrimSuffix(line, "\n"))
		if len(r) == 0 {
			continue
		}
		const end = 2 + groupWidth + 2 + labelWidth + 2 + valueWidth
		if len(r) < end || r[end-1] < '0' || r[end-1] > '9' {
			t.Errorf("misaligned row %q", line)
		}
		if len(r) > end {
			units++
		}
	}
	if units != 8 {
		t.Errorf("%d rows with units, want 8", units)
	}

	colored := render(s, true, true)
	if got := regexp.MustCompile("\x1b\\[[0-9]+m").ReplaceAllString(colored, ""); got != plain {
		t.Errorf("colors change the layout:\n%s", got)
	}
}
