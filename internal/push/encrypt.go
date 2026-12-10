package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
)

// recordSize is the aes128gcm record size advertised in the header. The
// payload always fits one record.
const recordSize = 4096

// MaxPayload is the most plaintext one message can carry, keeping the whole
// body (86-byte header, payload, delimiter, 16-byte tag) within the 4096
// bytes every push service must accept.
const MaxPayload = recordSize - 86 - 16 - 1

// encrypt seals a payload for a subscriber (RFC 8291) with a fresh sender
// key and salt.
func encrypt(payload []byte, uaPublic, authSecret []byte) ([]byte, error) {
	asKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("failed to generate sender key: %w", err)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("failed to generate salt: %w", err)
	}
	return encryptWith(payload, uaPublic, authSecret, asKey, salt)
}

// encryptWith is encrypt with the sender key and salt given, so the RFC
// 8291 test vector can pin them.
func encryptWith(payload, uaPublic, authSecret []byte, asKey *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("payload of %d bytes is over %d", len(payload), MaxPayload)
	}
	if len(authSecret) != 16 {
		return nil, fmt.Errorf("auth secret must be 16 bytes, got %d", len(authSecret))
	}
	if len(salt) != 16 {
		return nil, fmt.Errorf("salt must be 16 bytes, got %d", len(salt))
	}
	uaKey, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, fmt.Errorf("bad subscriber key: %w", err)
	}
	shared, err := asKey.ECDH(uaKey)
	if err != nil {
		return nil, fmt.Errorf("ECDH failed: %w", err)
	}
	asPublic := asKey.PublicKey().Bytes()

	// RFC 8291 §3.4: mix the auth secret and both public keys into the
	// input keying material, then derive the content key and nonce from
	// it and the salt (RFC 8188 §2.2).
	keyInfo := "WebPush: info\x00" + string(uaPublic) + string(asPublic)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, keyInfo, 32)
	if err != nil {
		return nil, fmt.Errorf("HKDF failed: %w", err)
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, fmt.Errorf("HKDF failed: %w", err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, fmt.Errorf("HKDF failed: %w", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, fmt.Errorf("HKDF failed: %w", err)
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, fmt.Errorf("AES failed: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("GCM failed: %w", err)
	}

	// Header: salt, record size, key id length, key id (the sender's
	// public key). Then the single, last record: payload plus delimiter 2.
	header := make([]byte, 0, 16+4+1+len(asPublic))
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, recordSize)
	header = append(header, byte(len(asPublic)))
	header = append(header, asPublic...)

	plaintext := append(append([]byte{}, payload...), 2)
	return gcm.Seal(header, nonce, plaintext, nil), nil
}
