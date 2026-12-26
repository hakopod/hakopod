package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"

	"filippo.io/age"
)

func SealCredentials(key []byte, id string, c Credentials) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("backup credential encryption requires the 32-byte authentication encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, data, []byte("hakopod-backup-credential-v1:"+id)), nil
}
func OpenCredentials(key []byte, d Destination) (Credentials, error) {
	var c Credentials
	if len(key) != 32 {
		return c, fmt.Errorf("backup credential encryption key is unavailable")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return c, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return c, err
	}
	if len(d.EncryptedCredentials) < gcm.NonceSize() {
		return c, fmt.Errorf("backup credentials are invalid")
	}
	data, err := gcm.Open(nil, d.EncryptedCredentials[:gcm.NonceSize()], d.EncryptedCredentials[gcm.NonceSize():], []byte("hakopod-backup-credential-v1:"+d.ID))
	if err != nil || json.Unmarshal(data, &c) != nil {
		return c, fmt.Errorf("backup credentials cannot be decrypted; preserve the original authentication encryption key")
	}
	if _, recipient, err := parseIdentity(c.EncryptionIdentity); err != nil || recipient != d.EncryptionRecipient {
		return c, fmt.Errorf("backup encryption identity does not match destination")
	}
	return c, nil
}

// NewEncryptionIdentity returns the key pair of a new destination. A generated
// key is hybrid (ML-KEM-768 with X25519), because a stolen backup can be kept
// until a quantum computer exists. A supplied key may be hybrid or X25519.
func NewEncryptionIdentity(raw string) (identity, recipient string, err error) {
	if raw == "" {
		key, err := age.GenerateHybridIdentity()
		if err != nil {
			return "", "", fmt.Errorf("generate backup encryption key: %w", err)
		}
		return key.String(), key.Recipient().String(), nil
	}
	if _, recipient, err = parseIdentity(raw); err != nil {
		// Never include the cause: it can quote the key.
		return "", "", fmt.Errorf("%w: encryption_identity must be an age secret key that starts with AGE-SECRET-KEY-PQ-1 or AGE-SECRET-KEY-1", ErrInput)
	}
	return raw, recipient, nil
}

func parseIdentity(raw string) (age.Identity, string, error) {
	if strings.HasPrefix(raw, "AGE-SECRET-KEY-PQ-1") {
		key, err := age.ParseHybridIdentity(raw)
		if err != nil {
			return nil, "", err
		}
		return key, key.Recipient().String(), nil
	}
	key, err := age.ParseX25519Identity(raw)
	if err != nil {
		return nil, "", err
	}
	return key, key.Recipient().String(), nil
}

// ParseIdentity reads a destination's private key. Destinations created before
// hybrid keys keep their X25519 key.
func ParseIdentity(raw string) (age.Identity, error) {
	key, _, err := parseIdentity(raw)
	return key, err
}

// ParseRecipient reads the public key that new backups are encrypted to.
func ParseRecipient(raw string) (age.Recipient, error) {
	if strings.HasPrefix(raw, "age1pq1") {
		return age.ParseHybridRecipient(raw)
	}
	return age.ParseX25519Recipient(raw)
}
