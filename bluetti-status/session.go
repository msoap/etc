package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
)

// Well-known protocol constants, the same for every station.
// Ported from bluetti-bt-lib, bluetti_bt_lib/bluetooth/encryption.py.
var (
	localAESKey = mustHex("459FC535808941F17091E0993EE3E93D")
	signingKey  = mustHex("4F19A16E3E87BDD9BD24D3E5495B88041511943CBC8B969ADE9641D0F56AF337")
	stationKey  = mustHex("04" +
		"A73ABF5D2232C8C1C72E68304343C272495E3A8FD6F30EA96DE2F4B3CE60B251" +
		"EE21AC667CF8A71E18B46B664EAEFFE3C489F24F695B6411DB7E22CCC85A8594")
)

// Handshake messages: magic, type, length, data, 2-byte sum of type..data.
var handshakeMagic = []byte("**")

const (
	msgChallenge         = 1
	msgChallengeResponse = 2
	msgChallengeAccepted = 3
	msgPeerPubkey        = 4
	msgLocalPubkey       = 5
	msgPubkeyAccepted    = 6
)

// session holds the encryption state of one connection:
//
//  1. The station sends a challenge, from which both sides derive a temporary key and IV.
//  2. Both sides exchange signed ephemeral P-256 keys, encrypted with the temporary key.
//  3. The ECDH shared secret encrypts everything else, with a random IV per message.
type session struct {
	stationKey []byte // verifies the station's signature

	tempKey, tempIV []byte
	peerKey         *ecdh.PublicKey
	privateKey      *ecdh.PrivateKey
	secureKey       []byte

	buf []byte // incomplete encrypted message
}

func newSession() *session { return &session{stationKey: stationKey} }

func (s *session) started() bool { return s.tempKey != nil }
func (s *session) ready() bool   { return s.secureKey != nil }

// receive processes one notification. It returns decrypted regular data and
// the handshake reply to send, if any.
func (s *session) receive(data []byte) (plain, reply []byte, err error) {
	// The magic can't be the start of an encrypted message: it would mean a 10 KB length.
	if len(s.buf) == 0 && bytes.HasPrefix(data, handshakeMagic) {
		reply, err = s.handleHandshake(data)
		return nil, reply, err
	}
	if !s.started() {
		return nil, nil, errors.New("received encrypted data before the challenge")
	}

	s.buf = append(s.buf, data...)
	for len(s.buf) >= 2 {
		header := 2 // length
		if s.ready() {
			header = 6 // length and IV seed
		}
		size := int(binary.BigEndian.Uint16(s.buf))
		total := header + (size+aes.BlockSize-1)/aes.BlockSize*aes.BlockSize
		if len(s.buf) < total {
			break
		}
		msg := s.buf[:total]
		s.buf = s.buf[total:]

		key, iv := s.tempKey, s.tempIV
		if s.ready() {
			key, iv = s.secureKey, md5Sum(msg[2:6])
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, nil, err
		}
		out := make([]byte, total-header)
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, msg[header:])
		out = out[:size]

		if !bytes.HasPrefix(out, handshakeMagic) {
			plain = append(plain, out...)
			continue
		}
		r, err := s.handleHandshake(out)
		if err != nil {
			return nil, nil, err
		}
		if r != nil {
			reply = r
		}
	}
	return plain, reply, nil
}

// encrypt wraps a message for sending, using the strongest key available so far.
func (s *session) encrypt(data []byte) ([]byte, error) {
	out := binary.BigEndian.AppendUint16(nil, uint16(len(data)))
	key, iv := s.tempKey, s.tempIV
	if s.ready() {
		seed := make([]byte, 4)
		rand.Read(seed) // never fails
		out = append(out, seed...)
		key, iv = s.secureKey, md5Sum(seed)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := make([]byte, (len(data)+aes.BlockSize-1)/aes.BlockSize*aes.BlockSize)
	copy(padded, data)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(padded, padded)
	return append(out, padded...), nil
}

// handleHandshake ignores the message checksum, like the reference library:
// the signature already protects the key exchange.
func (s *session) handleHandshake(msg []byte) (reply []byte, err error) {
	if len(msg) < 6 {
		return nil, fmt.Errorf("handshake message is too short: % x", msg)
	}
	kind, data := msg[2], msg[4:len(msg)-2]
	switch kind {
	case msgChallenge:
		return s.answerChallenge(data)
	case msgChallengeAccepted:
		return nil, nil
	case msgPeerPubkey:
		return s.exchangeKeys(data)
	case msgPubkeyAccepted:
		return nil, s.finish(data)
	}
	return nil, fmt.Errorf("unknown handshake message type %d", kind)
}

func (s *session) answerChallenge(data []byte) ([]byte, error) {
	if len(data) != 4 {
		return nil, fmt.Errorf("unexpected challenge length %d", len(data))
	}
	s.tempIV = md5Sum([]byte{data[3], data[2], data[1], data[0]})
	s.tempKey = make([]byte, len(localAESKey))
	for i := range s.tempKey {
		s.tempKey[i] = s.tempIV[i] ^ localAESKey[i]
	}
	return handshakeMessage(msgChallengeResponse, s.tempIV[8:12]), nil
}

func (s *session) exchangeKeys(data []byte) ([]byte, error) {
	if !s.started() {
		return nil, errors.New("received the station's key before the challenge")
	}
	if len(data) != 128 { // 64-byte key, 64-byte signature
		return nil, fmt.Errorf("unexpected key message length %d", len(data))
	}
	verifier, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), s.stationKey)
	if err != nil {
		return nil, err
	}
	pubkey, sig := data[:64], data[64:]
	r, sv := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(verifier, s.digest(pubkey), r, sv) {
		return nil, errors.New("the station's key has an invalid signature")
	}
	if s.peerKey, err = ecdh.P256().NewPublicKey(append([]byte{4}, pubkey...)); err != nil {
		return nil, err
	}

	if s.privateKey, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
		return nil, err
	}
	local := s.privateKey.PublicKey().Bytes()[1:] // without the "uncompressed" prefix
	signer, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), signingKey)
	if err != nil {
		return nil, err
	}
	if r, sv, err = ecdsa.Sign(rand.Reader, signer, s.digest(local)); err != nil {
		return nil, err
	}
	payload := make([]byte, 128)
	copy(payload, local)
	r.FillBytes(payload[64:96])
	sv.FillBytes(payload[96:])
	return s.encrypt(handshakeMessage(msgLocalPubkey, payload))
}

func (s *session) finish(data []byte) error {
	if s.privateKey == nil {
		return errors.New("key confirmation arrived before the key exchange")
	}
	if len(data) != 1 || data[0] != 0 {
		return fmt.Errorf("the power station rejected our key: % x", data)
	}
	secret, err := s.privateKey.ECDH(s.peerKey)
	if err != nil {
		return err
	}
	s.secureKey = secret
	return nil
}

// digest is what both sides sign: their public key followed by the temporary IV.
func (s *session) digest(pubkey []byte) []byte {
	h := sha256.New()
	h.Write(pubkey)
	h.Write(s.tempIV)
	return h.Sum(nil)
}

func handshakeMessage(kind byte, data []byte) []byte {
	body := append([]byte{kind, byte(len(data))}, data...)
	var sum uint16
	for _, b := range body {
		sum += uint16(b)
	}
	msg := append(bytes.Clone(handshakeMagic), body...)
	return binary.BigEndian.AppendUint16(msg, sum)
}

func md5Sum(data []byte) []byte {
	sum := md5.Sum(data)
	return sum[:]
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}
