package utils

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"

	"github.com/dhawalhost/leapmailr/config"
)

// EncryptionService handles encryption and decryption of sensitive data
type EncryptionService struct {
	key      []byte
	previous []byte // only set while rotating keys
}

// NewEncryptionService creates a new encryption service
// Uses the ENCRYPTION_KEY from environment (32 bytes for AES-256)
func NewEncryptionService() (*EncryptionService, error) {
	conf := config.GetConfig()
	if conf.EncryptionKey == "" {
		return nil, errors.New("ENCRYPTION_KEY not set in environment")
	}

	// Decode the base64 key
	key, err := base64.StdEncoding.DecodeString(conf.EncryptionKey)
	if err != nil {
		return nil, errors.New("invalid ENCRYPTION_KEY format, must be base64 encoded")
	}

	if len(key) != 32 {
		return nil, errors.New("ENCRYPTION_KEY must be 32 bytes (256 bits) when decoded")
	}

	e := &EncryptionService{key: key}
	if conf.EncryptionKeyPrevious != "" {
		if e.previous, err = base64.StdEncoding.DecodeString(conf.EncryptionKeyPrevious); err != nil || len(e.previous) != 32 {
			return nil, errors.New("ENCRYPTION_KEY_PREVIOUS must be 32 bytes, base64 encoded")
		}
	}
	return e, nil
}

// Encrypt encrypts plaintext using AES-256-GCM
// Returns base64-encoded ciphertext (nonce + encrypted data)
func (e *EncryptionService) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}

	block, err := aes.NewCipher(e.key)
	if err != nil {
		return "", err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	// Create a unique nonce for each encryption
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}

	// Encrypt and prepend nonce to the ciphertext
	ciphertext := gcm.Seal(nonce, nonce, []byte(plaintext), nil)

	// Return base64-encoded result for safe storage in database
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Decrypt decrypts base64-encoded ciphertext using AES-256-GCM
func (e *EncryptionService) Decrypt(ciphertext string) (string, error) {
	plain, err := decryptWith(e.key, ciphertext)
	if err != nil && e.previous != nil {
		return decryptWith(e.previous, ciphertext)
	}
	return plain, err
}

// NeedsRotation reports whether a value is still encrypted with the previous key
func (e *EncryptionService) NeedsRotation(ciphertext string) bool {
	if ciphertext == "" || e.previous == nil {
		return false
	}
	if _, err := decryptWith(e.key, ciphertext); err == nil {
		return false
	}
	_, err := decryptWith(e.previous, ciphertext)
	return err == nil
}

func decryptWith(key []byte, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}

	// Decode from base64
	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", errors.New("ciphertext too short")
	}

	// Extract nonce and ciphertext
	nonce, encrypted := data[:nonceSize], data[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, encrypted, nil)
	if err != nil {
		return "", err
	}

	return string(plaintext), nil
}

// GenerateEncryptionKey generates a new random 32-byte key for AES-256
// Returns base64-encoded key suitable for environment variable
func GenerateEncryptionKey() (string, error) {
	key := make([]byte, 32) // 256 bits
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(key), nil
}

// GenerateRandomString generates a random base64 string
func GenerateRandomString(length int) (string, error) {
	bytes := make([]byte, length)
	if _, err := io.ReadFull(rand.Reader, bytes); err != nil {
		return "", err
	}
	encoded := base64.URLEncoding.EncodeToString(bytes)
	if len(encoded) > length {
		return encoded[:length], nil
	}
	return encoded, nil
}
