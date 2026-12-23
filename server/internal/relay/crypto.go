package relay

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"golang.org/x/crypto/hkdf"
)

type Envelope struct {
	Type     string `json:"type"`
	ClientID string `json:"client_id,omitempty"`
	Payload  string `json:"payload,omitempty"`
}

type HandshakeC2H struct {
	CPub   string `json:"c_pub"`
	CNonce string `json:"c_nonce"`
	CProof string `json:"c_proof"`
}

type HandshakeH2C struct {
	HPub   string `json:"h_pub"`
	HNonce string `json:"h_nonce"`
	HProof string `json:"h_proof"`
}

type TunnelMessage struct {
	Op         string            `json:"op"`
	ID         string            `json:"id"`
	Method     string            `json:"method,omitempty"`
	Path       string            `json:"path,omitempty"`
	Status     int               `json:"status,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	SetCookies []string          `json:"set_cookies,omitempty"`
	BodyB64    string            `json:"body_b64,omitempty"`
	Data       string            `json:"data,omitempty"`
	Error      string            `json:"error,omitempty"`
}

const pskPBKDF2Iterations = 100_000

func DerivePSK(tunnelID, passphrase string) [32]byte {
	salt := []byte("teamva-e2e-v1-psk:" + tunnelID)
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, pskPBKDF2Iterations, 32)
	if err != nil {
		panic(err)
	}
	var out [32]byte
	copy(out[:], key)
	return out
}

func computeC2HProof(psk [32]byte, tunnelID string, cPub, cNonce []byte) []byte {
	mac := hmac.New(sha256.New, psk[:])
	mac.Write([]byte("c2h"))
	mac.Write([]byte(tunnelID))
	mac.Write(cPub)
	mac.Write(cNonce)
	return mac.Sum(nil)
}

func computeTranscript(tunnelID string, cPub, cNonce, hPub, hNonce []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("teamva-e2e-v1"))
	h.Write([]byte(tunnelID))
	h.Write(cPub)
	h.Write(cNonce)
	h.Write(hPub)
	h.Write(hNonce)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func computeH2CProof(psk [32]byte, transcript [32]byte) []byte {
	mac := hmac.New(sha256.New, psk[:])
	mac.Write([]byte("h2c"))
	mac.Write(transcript[:])
	return mac.Sum(nil)
}

func deriveSessionKeys(shared []byte, psk, transcript [32]byte) (keyC2H, keyH2C [32]byte, err error) {
	ikm := make([]byte, 0, len(shared)+len(psk))
	ikm = append(ikm, shared...)
	ikm = append(ikm, psk[:]...)
	reader := hkdf.New(sha256.New, ikm, transcript[:], []byte("teamva-e2e-v1-keys"))
	okm := make([]byte, 64)
	if _, err = io.ReadFull(reader, okm); err != nil {
		return keyC2H, keyH2C, err
	}
	copy(keyC2H[:], okm[:32])
	copy(keyH2C[:], okm[32:64])
	return keyC2H, keyH2C, nil
}

type SessionCipher struct {
	tunnelID string
	clientID string
	txAEAD   cipher.AEAD
	rxAEAD   cipher.AEAD
	txPrefix [4]byte
	rxPrefix [4]byte
	txMu     sync.Mutex
	rxMu     sync.Mutex
	txSeq    uint64
	rxSeq    uint64
}

func newSessionCipher(tunnelID, clientID string, keyC2H, keyH2C [32]byte, isClient bool) (*SessionCipher, error) {
	var txKey, rxKey [32]byte
	var txPrefix, rxPrefix [4]byte
	if isClient {
		txKey, rxKey = keyC2H, keyH2C
		txPrefix, rxPrefix = [4]byte{'C', '2', 'H', 0}, [4]byte{'H', '2', 'C', 0}
	} else {
		txKey, rxKey = keyH2C, keyC2H
		txPrefix, rxPrefix = [4]byte{'H', '2', 'C', 0}, [4]byte{'C', '2', 'H', 0}
	}
	txBlock, err := aes.NewCipher(txKey[:])
	if err != nil {
		return nil, err
	}
	txAEAD, err := cipher.NewGCM(txBlock)
	if err != nil {
		return nil, err
	}
	rxBlock, err := aes.NewCipher(rxKey[:])
	if err != nil {
		return nil, err
	}
	rxAEAD, err := cipher.NewGCM(rxBlock)
	if err != nil {
		return nil, err
	}
	return &SessionCipher{
		tunnelID: tunnelID,
		clientID: clientID,
		txAEAD:   txAEAD,
		rxAEAD:   rxAEAD,
		txPrefix: txPrefix,
		rxPrefix: rxPrefix,
	}, nil
}

func (s *SessionCipher) Encrypt(plaintext []byte) (string, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	s.txSeq++
	seq := s.txSeq
	var nonce [12]byte
	copy(nonce[:4], s.txPrefix[:])
	binary.BigEndian.PutUint64(nonce[4:], seq)
	aad := fmt.Sprintf("%s:%s:%d", s.tunnelID, s.clientID, seq)
	ct := s.txAEAD.Seal(nil, nonce[:], plaintext, []byte(aad))
	frame := make([]byte, 8+len(ct))
	binary.BigEndian.PutUint64(frame[:8], seq)
	copy(frame[8:], ct)
	return base64.StdEncoding.EncodeToString(frame), nil
}

func (s *SessionCipher) Decrypt(payloadB64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(payloadB64)
	if err != nil || len(raw) < 8+16 {
		return nil, errors.New("invalid encrypted frame")
	}
	seq := binary.BigEndian.Uint64(raw[:8])
	s.rxMu.Lock()
	defer s.rxMu.Unlock()
	if seq <= s.rxSeq {
		return nil, errors.New("replayed or out-of-order frame")
	}
	var nonce [12]byte
	copy(nonce[:4], s.rxPrefix[:])
	binary.BigEndian.PutUint64(nonce[4:], seq)
	aad := fmt.Sprintf("%s:%s:%d", s.tunnelID, s.clientID, seq)
	pt, err := s.rxAEAD.Open(nil, nonce[:], raw[8:], []byte(aad))
	if err != nil {
		return nil, errors.New("frame authentication failed")
	}
	s.rxSeq = seq
	return pt, nil
}

func HostAcceptHandshake(tunnelID, clientID, passphrase string, c2h HandshakeC2H) (*SessionCipher, HandshakeH2C, error) {
	psk := DerivePSK(tunnelID, passphrase)
	return HostAcceptHandshakeWithPSK(psk[:], tunnelID, clientID, c2h)
}

func HostAcceptHandshakeWithPSK(psk []byte, tunnelID, clientID string, c2h HandshakeC2H) (*SessionCipher, HandshakeH2C, error) {
	if len(psk) != 32 {
		return nil, HandshakeH2C{}, errors.New("invalid pre-shared key length")
	}
	var pskArr [32]byte
	copy(pskArr[:], psk)
	cPubBytes, err := base64.StdEncoding.DecodeString(c2h.CPub)
	if err != nil || len(cPubBytes) != 32 {
		return nil, HandshakeH2C{}, errors.New("invalid client public key")
	}
	cNonce, err := base64.StdEncoding.DecodeString(c2h.CNonce)
	if err != nil || len(cNonce) != 16 {
		return nil, HandshakeH2C{}, errors.New("invalid client nonce")
	}
	cProof, err := base64.StdEncoding.DecodeString(c2h.CProof)
	if err != nil || len(cProof) != 32 {
		return nil, HandshakeH2C{}, errors.New("invalid client proof")
	}
	expected := computeC2HProof(pskArr, tunnelID, cPubBytes, cNonce)
	if subtle.ConstantTimeCompare(expected, cProof) != 1 {
		return nil, HandshakeH2C{}, errors.New("client authentication failed")
	}
	curve := ecdh.X25519()
	peerPub, err := curve.NewPublicKey(cPubBytes)
	if err != nil {
		return nil, HandshakeH2C{}, errors.New("invalid X25519 peer key")
	}
	hPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, HandshakeH2C{}, err
	}
	hPubBytes := hPriv.PublicKey().Bytes()
	hNonce := make([]byte, 16)
	if _, err := rand.Read(hNonce); err != nil {
		return nil, HandshakeH2C{}, err
	}
	shared, err := hPriv.ECDH(peerPub)
	if err != nil {
		return nil, HandshakeH2C{}, err
	}
	transcript := computeTranscript(tunnelID, cPubBytes, cNonce, hPubBytes, hNonce)
	keyC2H, keyH2C, err := deriveSessionKeys(shared, pskArr, transcript)
	if err != nil {
		return nil, HandshakeH2C{}, err
	}
	hProof := computeH2CProof(pskArr, transcript)
	sess, err := newSessionCipher(tunnelID, clientID, keyC2H, keyH2C, false)
	if err != nil {
		return nil, HandshakeH2C{}, err
	}
	return sess, HandshakeH2C{
		HPub:   base64.StdEncoding.EncodeToString(hPubBytes),
		HNonce: base64.StdEncoding.EncodeToString(hNonce),
		HProof: base64.StdEncoding.EncodeToString(hProof),
	}, nil
}

type ClientHandshake struct {
	tunnelID string
	psk      [32]byte
	cPriv    *ecdh.PrivateKey
	cPub     []byte
	cNonce   []byte
}

func StartClientHandshake(tunnelID, passphrase string) (*ClientHandshake, HandshakeC2H, error) {
	curve := ecdh.X25519()
	cPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, HandshakeC2H{}, err
	}
	cPub := cPriv.PublicKey().Bytes()
	cNonce := make([]byte, 16)
	if _, err := rand.Read(cNonce); err != nil {
		return nil, HandshakeC2H{}, err
	}
	psk := DerivePSK(tunnelID, passphrase)
	cProof := computeC2HProof(psk, tunnelID, cPub, cNonce)
	return &ClientHandshake{
		tunnelID: tunnelID,
		psk:      psk,
		cPriv:    cPriv,
		cPub:     cPub,
		cNonce:   cNonce,
	}, HandshakeC2H{
		CPub:   base64.StdEncoding.EncodeToString(cPub),
		CNonce: base64.StdEncoding.EncodeToString(cNonce),
		CProof: base64.StdEncoding.EncodeToString(cProof),
	}, nil
}

func (c *ClientHandshake) Finish(clientID string, h2c HandshakeH2C) (*SessionCipher, error) {
	hPubBytes, err := base64.StdEncoding.DecodeString(h2c.HPub)
	if err != nil || len(hPubBytes) != 32 {
		return nil, errors.New("invalid host public key")
	}
	hNonce, err := base64.StdEncoding.DecodeString(h2c.HNonce)
	if err != nil || len(hNonce) != 16 {
		return nil, errors.New("invalid host nonce")
	}
	hProof, err := base64.StdEncoding.DecodeString(h2c.HProof)
	if err != nil || len(hProof) != 32 {
		return nil, errors.New("invalid host proof")
	}
	transcript := computeTranscript(c.tunnelID, c.cPub, c.cNonce, hPubBytes, hNonce)
	expected := computeH2CProof(c.psk, transcript)
	if subtle.ConstantTimeCompare(expected, hProof) != 1 {
		return nil, errors.New("host authentication failed: wrong passphrase or MITM detected")
	}
	peerPub, err := ecdh.X25519().NewPublicKey(hPubBytes)
	if err != nil {
		return nil, err
	}
	shared, err := c.cPriv.ECDH(peerPub)
	if err != nil {
		return nil, err
	}
	keyC2H, keyH2C, err := deriveSessionKeys(shared, c.psk, transcript)
	if err != nil {
		return nil, err
	}
	return newSessionCipher(c.tunnelID, clientID, keyC2H, keyH2C, true)
}
