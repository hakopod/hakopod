package platformbackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/hakopod/hakopod/internal/backup"
)

type memoryObjects struct {
	backup.ObjectStore
	data []byte
}

func (m *memoryObjects) Put(_ context.Context, _ string, r io.Reader, _ int64) (int64, string, error) {
	data, err := io.ReadAll(r)
	m.data = data
	sum := sha256.Sum256(data)
	return int64(len(data)), hex.EncodeToString(sum[:]), err
}
func (m *memoryObjects) Get(context.Context, string) (io.ReadCloser, int64, error) {
	return io.NopCloser(bytes.NewReader(m.data)), int64(len(m.data)), nil
}
func (m *memoryObjects) Close() {}

type memoryArtifacts struct {
	ArtifactRepository
	destination backup.Destination
	artifact    StoredArtifact
}

func (m *memoryArtifacts) BackupDestination(context.Context, string) (backup.Destination, error) {
	return m.destination, nil
}
func (m *memoryArtifacts) ReservePlatformRecoveryUpload(context.Context, Operation, string) error {
	return nil
}
func (m *memoryArtifacts) StagePlatformRecoveryArtifact(_ context.Context, op Operation, manifest Manifest, key string, size int64, digest string) (StoredArtifact, error) {
	m.artifact = StoredArtifact{ID: op.ID, DestinationID: m.destination.ID, ObjectKey: key, EncryptedBytes: size, EncryptedSHA256: digest, Manifest: manifest}
	return m.artifact, nil
}
func (m *memoryArtifacts) PlatformRecoveryArtifact(context.Context, string) (StoredArtifact, error) {
	return m.artifact, nil
}

func TestEncryptedStoreReadsHybridAndX25519Destinations(t *testing.T) {
	classic, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	for name, supplied := range map[string]string{"mlkem768x25519": "", "X25519": classic.String()} {
		t.Run(name, func(t *testing.T) {
			identity, recipient, err := backup.NewEncryptionIdentity(supplied)
			if err != nil {
				t.Fatal(err)
			}
			key := bytes.Repeat([]byte{7}, 32)
			d := backup.Destination{ID: strings.Repeat("a", 32), Revision: 1, EncryptionRecipient: recipient}
			if d.EncryptedCredentials, err = backup.SealCredentials(key, d.ID, backup.Credentials{EncryptionIdentity: identity}); err != nil {
				t.Fatal(err)
			}
			objects := &memoryObjects{}
			store := &EncryptedStore{Repo: &memoryArtifacts{destination: d}, CredentialKey: key, ObjectStore: func(backup.Destination, backup.Credentials) backup.ObjectStore { return objects }}
			const content = "platform archive"
			id, err := store.PutEncrypted(context.Background(), Operation{ID: strings.Repeat("b", 32), DestinationID: d.ID, DestinationRevision: 1}, Manifest{DestinationID: d.ID}, func(w io.Writer) error {
				_, err := io.WriteString(w, content)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(objects.data, []byte("\n-> "+name+" ")) || bytes.Contains(objects.data, []byte(content)) {
				t.Fatal("archive is not encrypted with the destination's key type")
			}
			plain, err := store.OpenDecrypted(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			defer plain.Close()
			if got, err := io.ReadAll(plain); err != nil || string(got) != content {
				t.Fatalf("round trip returned %q: %v", got, err)
			}
		})
	}
}
