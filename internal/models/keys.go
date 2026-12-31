package models

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
)

const keyPrefix = "sk-hakopod-"

// hexID is the format of store.NewID.
var hexID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewKey derives nothing: it returns 256 random bits as "sk-hakopod-…" and the
// hex SHA-256 of that whole string.
func NewKey() (value, hash string, err error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", "", err
	}
	value = keyPrefix + base64.RawURLEncoding.EncodeToString(random)
	sum := sha256.Sum256([]byte(value))
	return value, hex.EncodeToString(sum[:]), nil
}

// SealKey and OpenKey encrypt a key value for storage. The key ID is bound to
// the ciphertext, so a value copied to another row cannot be opened.
func SealKey(secret []byte, id, value string) ([]byte, error) {
	if len(secret) != 32 || !hexID.MatchString(id) || len(value) < 32 || len(value) > 128 {
		return nil, errors.New("model key configuration is invalid")
	}
	gcm, err := keyCipher(secret)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(value), keyLabel(id)), nil
}

func OpenKey(secret []byte, id string, sealed []byte) (string, error) {
	if len(secret) != 32 {
		return "", errors.New("the encryption key for model keys is unavailable")
	}
	gcm, err := keyCipher(secret)
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", errors.New("the stored model key is invalid")
	}
	plain, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], keyLabel(id))
	if err != nil {
		return "", errors.New("the stored model key cannot be decrypted")
	}
	return string(plain), nil
}

func keyLabel(id string) []byte { return []byte("hakopod-model-key-v1:" + id) }

// SealHubToken and OpenHubToken encrypt a Hugging Face token. The project and
// environment are bound to it, so a row copied to another one cannot be opened.
func SealHubToken(secret []byte, project, environment, token string) ([]byte, error) {
	if len(secret) != 32 {
		return nil, errors.New("the encryption key for saved tokens is unavailable")
	}
	if project == "" || environment == "" || !ValidHubToken(token) {
		return nil, errors.New("the Hugging Face token is invalid")
	}
	gcm, err := keyCipher(secret)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(token), hubTokenLabel(project, environment)), nil
}

func OpenHubToken(secret []byte, project, environment string, sealed []byte) (string, error) {
	if len(secret) != 32 {
		return "", errors.New("the encryption key for saved tokens is unavailable")
	}
	gcm, err := keyCipher(secret)
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", errors.New("the saved Hugging Face token is invalid")
	}
	plain, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], hubTokenLabel(project, environment))
	if err != nil {
		return "", errors.New("the saved Hugging Face token cannot be decrypted; save it again")
	}
	return string(plain), nil
}

// Names of projects and environments have no slash.
func hubTokenLabel(project, environment string) []byte {
	return []byte("hakopod-hugging-face-token-v1:" + project + "/" + environment)
}

func keyCipher(secret []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
