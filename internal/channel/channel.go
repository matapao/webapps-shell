// Package channel carries one request and one streamed reply between a browser
// and a shell. The caller chooses the trusted signing key and allowed origins.
// A verified device key proves possession only. The caller still authorizes
// the device, installation and action on every request.
package channel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"math/big"
)

// ClientJS is the browser implementation for the trusted worker.
//
//go:embed client.js
var ClientJS string

// WebApps channel v1 uses P-256 uncompressed points and raw ECDSA r || s.
// All digests are SHA-256. The binding commits to the protocol, endpoint,
// exact page origin and pinned signing key. Both ephemeral points are fresh.
//
//	POST 01 || client point -> server point || signature over binding || client point || server point
//	POST 02 || id || sealed(device point || device signature || request) -> reply records
//
// id is the digest of the signed handshake. Each side uses it as the HKDF
// salt for two AES-256-GCM keys. Request nonce zero is used once. Reply
// nonces count from zero. A reply record is a four-byte big-endian plaintext
// length followed by sealed bytes. The length is authenticated. A final
// empty record is mandatory, including for an empty reply.
const (
	version    = "WebApps channel v1 P256 HKDF-SHA256 AES256GCM\x00"
	proofLabel = "WebApps device proof v1\x00"
	pointSize  = 65
	sigSize    = 64
	tagSize    = 16
	recordSize = 64 << 10
	maxRecords = 1 << 20
	maxReply   = 1 << 30
	maxRequest = 64<<20 + 32<<10 // full document plus the request metadata
)

type digest = [sha256.Size]byte

func binding(key *ecdsa.PrivateKey, host, path, origin string) (digest, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return digest{}, errors.New("expected a P-256 signing key")
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return digest{}, err
	}
	return sha256.Sum256(append([]byte(version+host+"\x00"+path+"\x00"+origin+"\x00"), pub...)), nil
}

type exchange struct {
	binding digest
	request cipher.AEAD
	reply   cipher.AEAD
}

func newExchange(key *ecdsa.PrivateKey, bound digest, client []byte) (digest, *exchange, []byte, error) {
	peer, err := ecdh.P256().NewPublicKey(client)
	if err != nil {
		return digest{}, nil, nil, err
	}
	ephemeral, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return digest{}, nil, nil, err
	}
	secret, err := ephemeral.ECDH(peer)
	if err != nil {
		return digest{}, nil, nil, err
	}
	defer clear(secret)
	server := ephemeral.PublicKey().Bytes()
	id := sha256.Sum256(append(append(bound[:], client...), server...))
	r, s, err := ecdsa.Sign(rand.Reader, key, id[:])
	if err != nil {
		return digest{}, nil, nil, err
	}
	answer := make([]byte, pointSize+sigSize)
	copy(answer, server)
	r.FillBytes(answer[pointSize : pointSize+32])
	s.FillBytes(answer[pointSize+32:])
	up, err := trafficKey(secret, id, "request")
	if err != nil {
		return digest{}, nil, nil, err
	}
	down, err := trafficKey(secret, id, "reply")
	if err != nil {
		return digest{}, nil, nil, err
	}
	return id, &exchange{bound, up, down}, answer, nil
}

func trafficKey(secret []byte, id digest, direction string) (cipher.AEAD, error) {
	raw, err := hkdf.Key(sha256.New, secret, id[:], direction, 32)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(counter uint32) []byte {
	var iv [12]byte
	binary.BigEndian.PutUint32(iv[8:], counter)
	return iv[:]
}

func (x *exchange) open(id digest, body []byte) ([]byte, []byte, bool) {
	plain, err := x.request.Open(body[:0], nonce(0), body, id[:])
	if err != nil || len(plain) < pointSize+sigSize {
		return nil, nil, false
	}
	device, sig, data := plain[:pointSize:pointSize], plain[pointSize:pointSize+sigSize], plain[pointSize+sigSize:]
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), device)
	if err != nil {
		return nil, nil, false
	}
	hash := sha256.Sum256(data)
	proof := sha256.Sum256(append(append(append([]byte(proofLabel), id[:]...), device...), hash[:]...))
	if !ecdsa.Verify(pub, proof[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, nil, false
	}
	return device, data, true
}
