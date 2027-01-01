package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrFactorUnproven refuses a security change in a session that signed in with
// less than the account asks for.
var ErrFactorUnproven = errors.New("this session has not proven the second factor of your account; verify it under Account security, then try again. A CLI needs a new sign-in from a verified session")

const recoveryCodeCount = 10

func RecoveryDigest(code string) []byte {
	sum := sha256.Sum256([]byte(strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))))
	return sum[:]
}

// RequireProvenFactorTx locks the account and refuses unless it has no second
// factor yet or this session proved one. It reports whether a factor exists.
// Adding, replacing and removing a factor and issuing recovery codes all pass
// here, at the moment they take effect: a password alone must not be enough to
// enrol a factor of one's own on an account that is already protected.
// The policy row is locked first, in the order policy changes use.
func (s *Store) RequireProvenFactorTx(ctx context.Context, tx pgx.Tx, p Principal) (bool, error) {
	if _, err := tx.Exec(ctx, "SELECT 1 FROM organization_security WHERE singleton FOR SHARE"); err != nil {
		return false, err
	}
	var id string
	err := tx.QueryRow(ctx, "SELECT id FROM identities WHERE id=$1 AND NOT disabled FOR UPDATE", p.ID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrUnauthorized
	}
	if err != nil {
		return false, err
	}
	// A separate statement, so it sees a factor committed while waiting above.
	return provenFactor(ctx, tx, p, "browser")
}

// provenFactor reads whether the account has a factor, and refuses when it has
// one that this session did not prove.
func provenFactor(ctx context.Context, q rowQuerier, p Principal, kinds ...string) (bool, error) {
	var enrolled, verified bool
	err := q.QueryRow(ctx, `SELECT i.totp_secret IS NOT NULL OR EXISTS(SELECT 1 FROM passkeys WHERE identity_id=i.id),k.mfa_verified
 FROM identities i JOIN api_keys k ON k.identity_id=i.id WHERE i.id=$1 AND NOT i.disabled AND k.id=$2 AND k.kind=ANY($3) AND k.revoked_at IS NULL AND k.expires_at>now()`, p.ID, p.KeyID, kinds).Scan(&enrolled, &verified)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrUnauthorized
	}
	if err != nil {
		return false, err
	}
	if enrolled && !verified {
		return true, ErrFactorUnproven
	}
	return enrolled, nil
}

// RequireProvenSession guards what gives somebody control over other accounts or
// the server, or leaves a way in after the password is reset: administrators of
// the installation, a project or a team, keys with such rights, host access,
// sign-in providers, mail delivery, copies of the management database and the
// routes that internal/api lists as provenRoutes. With some of these a password
// alone could reach a factor reset after all. A CLI session is judged by the
// assurance of the browser session that approved it. A machine key passes,
// because issuing an installation-wide key asks for the proof.
func (s *Store) RequireProvenSession(ctx context.Context, q rowQuerier, p Principal) error {
	if p.CredentialType == "machine" {
		return nil
	}
	_, err := provenFactor(ctx, q, p, "browser", "cli")
	return err
}

// RequireProvenFactor checks before a change begins, so nobody completes a
// ceremony that would be refused at the end.
func (s *Store) RequireProvenFactor(ctx context.Context, p Principal) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = s.RequireProvenFactorTx(ctx, tx, p)
	return err
}

// VerifySession records that this session proved a second factor.
func (s *Store) VerifySession(ctx context.Context, p Principal) error {
	tag, err := s.Pool.Exec(ctx, "UPDATE api_keys SET mfa_verified=true WHERE id=$1 AND identity_id=$2 AND kind='browser' AND revoked_at IS NULL AND expires_at>now()", p.KeyID, p.ID)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrUnauthorized
	}
	return err
}

// IssueRecoveryCodesTx replaces any earlier set, so the codes a person saved
// last are the ones that work. The codes are returned once and stored hashed.
func (s *Store) IssueRecoveryCodesTx(ctx context.Context, tx pgx.Tx, identity string) ([]string, error) {
	if _, err := tx.Exec(ctx, "DELETE FROM recovery_codes WHERE identity_id=$1", identity); err != nil {
		return nil, err
	}
	codes := make([]string, 0, recoveryCodeCount)
	for range recoveryCodeCount {
		random := make([]byte, 8)
		if _, err := rand.Read(random); err != nil {
			return nil, err
		}
		encoded := strings.ToUpper(hex.EncodeToString(random))
		code := encoded[:8] + "-" + encoded[8:]
		if _, err := tx.Exec(ctx, "INSERT INTO recovery_codes(identity_id,digest) VALUES($1,$2)", identity, RecoveryDigest(code)); err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, nil
}

// ReplaceRecoveryCodes issues a new set for an account that has a factor.
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, p Principal) ([]string, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	enrolled, err := s.RequireProvenFactorTx(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	if !enrolled {
		return nil, fmt.Errorf("%w: add an authenticator or passkey first", ErrInput)
	}
	codes, err := s.IssueRecoveryCodesTx(ctx, tx, p.ID)
	if err != nil {
		return nil, err
	}
	if err = auditIdentityTx(ctx, tx, p, "mfa.recovery-codes", p.ID, nil); err != nil {
		return nil, err
	}
	return codes, tx.Commit(ctx)
}

func auditIdentityTx(ctx context.Context, tx pgx.Tx, p Principal, action, resource string, metadata any) error {
	if metadata == nil {
		metadata = map[string]string{}
	}
	_, err := tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,$3,$4,$5)", p.ID, p.KeyID, action, resource, JSON(metadata))
	return err
}

// ResetFactors lets an administrator readmit a person who lost every factor.
// Their password still applies, and they enrol again after signing in. An
// administrator who has a factor must have proven it in this session; one
// without a factor may reset others too. Nobody can use this on their own
// account, where it would remove a factor without proving one.
func (s *Store) ResetFactors(ctx context.Context, p Principal, id string) error {
	if p.CredentialType != "browser" || !p.IsAdmin() {
		return ErrForbidden
	}
	if id == p.ID {
		return fmt.Errorf("%w: change your own sign-in methods under Account security", ErrInput)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = s.RequireProvenSession(ctx, tx, p); err != nil {
		return err
	}
	var owner bool
	if err = tx.QueryRow(ctx, "SELECT owner FROM identities WHERE id=$1 AND email IS NOT NULL FOR UPDATE", id).Scan(&owner); err != nil {
		return err
	}
	if owner {
		return fmt.Errorf("%w: reset the installation owner with hakopod-server factor-reset on the server", ErrInput)
	}
	if err = resetFactorsTx(ctx, tx, id); err != nil {
		return err
	}
	if err = auditIdentityTx(ctx, tx, p, "mfa.reset", id, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ResetFactorsFromHost is the same for someone with access to the server
// itself, and the only way for the owner account, which administrators cannot
// change.
func (s *Store) ResetFactorsFromHost(ctx context.Context, email, actor string) error {
	email, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	if len(actor) > 64 {
		actor = actor[:64]
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, "SELECT id FROM identities WHERE lower(email)=$1 FOR UPDATE", email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: no account uses this address", ErrInput)
	}
	if err != nil {
		return err
	}
	if err = resetFactorsTx(ctx, tx, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO audit_events(identity_id,action,resource,metadata) VALUES('system','mfa.reset',$1,$2)", id, JSON(map[string]string{"host_user": actor})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// resetFactorsTx removes every factor and ends whatever was signed in or half
// finished with them. API keys are separate credentials and stay.
func resetFactorsTx(ctx context.Context, tx pgx.Tx, id string) error {
	for _, statement := range []string{
		"UPDATE identities SET totp_secret=NULL,totp_step=-1,failed_logins=0,locked_until=NULL,updated_at=now() WHERE id=$1",
		"DELETE FROM passkeys WHERE identity_id=$1",
		"DELETE FROM recovery_codes WHERE identity_id=$1",
		"DELETE FROM auth_challenges WHERE data->>'identity_id'=$1",
	} {
		if _, err := tx.Exec(ctx, statement, id); err != nil {
			return err
		}
	}
	return endSessionsTx(ctx, tx, id)
}

func endSessionsTx(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, "UPDATE api_keys SET revoked_at=now() WHERE identity_id=$1 AND kind IN ('browser','cli') AND revoked_at IS NULL", id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE device_codes SET approved=false WHERE identity_id=$1 AND consumed_at IS NULL", id)
	return err
}
