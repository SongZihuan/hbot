package service

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
)

// SealAlgorithm identifies the envelope encryption scheme used by Seal and SetSealed.
const SealAlgorithm = "x25519-hkdf-sha256-aes-256-gcm"

// Seal encrypts plaintext to serverPubKey using an ephemeral X25519 key pair,
// HKDF-SHA256 key derivation, and AES-256-GCM authenticated with ephPub.
// The returned wire format is ephPub(32) || nonce(12) || ciphertext.
func Seal(serverPubKey []byte, plaintext string) ([]byte, error) {
	serverPub, err := ecdh.X25519().NewPublicKey(serverPubKey)
	if err != nil {
		return nil, fmt.Errorf("secret: invalid server public key: %w", err)
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("secret: generate ephemeral key: %w", err)
	}
	shared, err := eph.ECDH(serverPub)
	if err != nil {
		return nil, fmt.Errorf("secret: ecdh: %w", err)
	}
	ephPub := eph.PublicKey().Bytes()
	key, err := deriveSealKey(shared, ephPub, serverPubKey)
	if err != nil {
		return nil, fmt.Errorf("secret: derive seal key: %w", err)
	}
	nonce, ct, err := gcmSeal(key, []byte(plaintext), ephPub)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(ephPub)+len(nonce)+len(ct))
	out = append(out, ephPub...)
	out = append(out, nonce...)
	out = append(out, ct...)
	return out, nil
}

func unseal(priv *ecdh.PrivateKey, sealed []byte) (string, error) {
	if len(sealed) < keySize+nonceSize+16 {
		return "", fmt.Errorf("secret: sealed payload is truncated")
	}
	ephPub := sealed[:keySize]
	nonce := sealed[keySize : keySize+nonceSize]
	ct := sealed[keySize+nonceSize:]
	peer, err := ecdh.X25519().NewPublicKey(ephPub)
	if err != nil {
		return "", fmt.Errorf("secret: invalid ephemeral public key: %w", err)
	}
	shared, err := priv.ECDH(peer)
	if err != nil {
		return "", fmt.Errorf("secret: ecdh: %w", err)
	}
	key, err := deriveSealKey(shared, ephPub, priv.PublicKey().Bytes())
	if err != nil {
		return "", fmt.Errorf("secret: derive seal key: %w", err)
	}
	plain, err := gcmOpen(key, nonce, ct, ephPub)
	if err != nil {
		return "", fmt.Errorf("secret: decrypt sealed payload: %w", err)
	}
	return string(plain), nil
}

func deriveSealKey(shared, ephPub, serverPub []byte) ([]byte, error) {
	salt := append(append([]byte(nil), ephPub...), serverPub...)
	return hkdf.Key(sha256.New, shared, salt, "hbot/secret/seal", keySize)
}

func gcmSeal(key, plaintext, aad []byte) ([]byte, []byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("secret: generate nonce: %w", err)
	}
	return nonce, gcm.Seal(nil, nonce, plaintext, aad), nil
}

func gcmOpen(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("secret: invalid nonce size")
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secret: aes cipher: %w", err)
	}
	return cipher.NewGCM(block)
}
