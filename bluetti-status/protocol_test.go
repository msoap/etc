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
			1213: 245, 1314: 2301}}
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

func readFrom(t *testing.T, f *fakeStation, encrypted bool) (map[uint16]uint16, error) {
	saved := stationKey
	stationKey, _ = f.signer.PublicKey.Bytes()
	defer func() { stationKey = saved }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return readRegisters(ctx, f, encrypted)
}

func TestRead(t *testing.T) {
	const want = `{"model":"AC180","soc_percent":87,"battery_status":"charging","dc_in_w":200,"ac_in_w":950,"dc_in_v":24.5,"ac_in_v":230.1,"dc_out_w":5,"ac_out_w":70000,` +
		`"hours_to_full":1.5,"hours_to_empty":12.3,"raw":{"100":520,"101":12,"103":1,"104":15,"105":123}}`
	for name, encrypted := range map[string]bool{"plain": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) {
			regs, err := readFrom(t, newFakeStation(t, encrypted), encrypted)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(decode(regs, 0.1))
			if string(got) != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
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
				regs, err := readRegisters(t.Context(), f, false)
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
	if _, err := readRegisters(t.Context(), f, false); err == nil {
		t.Error("no error when a required register is refused")
	}
}

func TestRejectsUntrustedStation(t *testing.T) {
	f := newFakeStation(t, true)
	if _, err := readRegisters(t.Context(), f, true); err == nil {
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
		if err := show(&out, decode(nil, 0.1), readOptions{verbose: verbose}); err != nil {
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
	if units != 6 {
		t.Errorf("%d rows with units, want 6", units)
	}

	colored := render(s, true, true)
	if got := regexp.MustCompile("\x1b\\[[0-9]+m").ReplaceAllString(colored, ""); got != plain {
		t.Errorf("colors change the layout:\n%s", got)
	}
}
