package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// HuggingFaceTokenState says when a token was saved, or nil when there is none.
// Only someone who can deploy a model there may ask.
func (s *Store) HuggingFaceTokenState(ctx context.Context, p Principal, project, environment string) (*time.Time, error) {
	if !p.AllowsDatabase(project, environment, true) {
		return nil, ErrForbidden
	}
	var at time.Time
	err := s.Pool.QueryRow(ctx, "SELECT updated_at FROM model_hugging_face_tokens WHERE project=$1 AND environment=$2", project, environment).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &at, err
}

// SaveHuggingFaceToken adds or replaces the token of one project environment.
func (s *Store) SaveHuggingFaceToken(ctx context.Context, p Principal, project, environment, token string) (time.Time, error) {
	var at time.Time
	if !p.AllowsDatabase(project, environment, true) {
		return at, ErrForbidden
	}
	if !models.ValidHubToken(token) {
		return at, fmt.Errorf("%w: a Hugging Face token is one line of 8 to 512 letters, digits and symbols", ErrInput)
	}
	sealed, err := models.SealHubToken(s.ModelKeySecret, project, environment, token)
	if err != nil {
		return at, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return at, err
	}
	defer tx.Rollback(ctx)
	var replaced bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM model_hugging_face_tokens WHERE project=$1 AND environment=$2)", project, environment).Scan(&replaced); err != nil {
		return at, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO model_hugging_face_tokens(project,environment,sealed) VALUES($1,$2,$3)
 ON CONFLICT(project,environment) DO UPDATE SET sealed=EXCLUDED.sealed,updated_at=now() RETURNING updated_at`, project, environment, sealed).Scan(&at)
	var missing *pgconn.PgError
	if errors.As(err, &missing) && missing.Code == "23503" {
		return at, fmt.Errorf("%w: this project or environment does not exist", ErrInput)
	}
	if err != nil {
		return at, err
	}
	if err = auditModel(ctx, tx, p, "model.hugging_face_token.save", project+"/"+environment, map[string]any{"project": project, "environment": environment, "replaced": replaced}); err != nil {
		return at, err
	}
	return at, tx.Commit(ctx)
}

// DeleteHuggingFaceToken reports whether there was one.
func (s *Store) DeleteHuggingFaceToken(ctx context.Context, p Principal, project, environment string) (bool, error) {
	if !p.AllowsDatabase(project, environment, true) {
		return false, ErrForbidden
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	result, err := tx.Exec(ctx, "DELETE FROM model_hugging_face_tokens WHERE project=$1 AND environment=$2", project, environment)
	if err != nil || result.RowsAffected() == 0 {
		return false, err
	}
	if err = auditModel(ctx, tx, p, "model.hugging_face_token.delete", project+"/"+environment, map[string]any{"project": project, "environment": environment}); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// HuggingFaceToken opens the token for a request to huggingface.co. It is empty
// when none is saved. The caller has checked access to the environment.
func (s *Store) HuggingFaceToken(ctx context.Context, project, environment string) (string, error) {
	var sealed []byte
	err := s.Pool.QueryRow(ctx, "SELECT sealed FROM model_hugging_face_tokens WHERE project=$1 AND environment=$2", project, environment).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	token, err := models.OpenHubToken(s.ModelKeySecret, project, environment, sealed)
	if err != nil {
		// For example after a restore with another encryption key. A retry never helps.
		return "", &models.HubError{Code: models.HubTokenRefused, Message: "The saved Hugging Face token cannot be read on this server. Save it again, or remove it to use public models only."}
	}
	return token, nil
}
