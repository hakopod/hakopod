package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type creatorKey struct{}

// WithCreator names who creates device codes, sign-in challenges and OAuth
// clients in ctx. The name must not reveal a network address.
func WithCreator(ctx context.Context, creator string) context.Context {
	return context.WithValue(ctx, creatorKey{}, creator)
}

func creatorOf(ctx context.Context) string {
	creator, _ := ctx.Value(creatorKey{}).(string)
	return creator
}

// makeRoom keeps a table that anyone can fill at its limit. When it is full, the
// oldest row of the creator with the most rows goes, so one sender only pushes
// out its own rows. removable limits which rows count and may go. The caller
// holds the lock of the table, and table and removable are constants.
func makeRoom(ctx context.Context, tx pgx.Tx, table, removable string, limit int) error {
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE "+removable).Scan(&count); err != nil || count < limit {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE id IN (
		SELECT id FROM `+table+` WHERE `+removable+` AND creator=(
			SELECT creator FROM `+table+` WHERE `+removable+` GROUP BY creator ORDER BY count(*) DESC,min(created_at) LIMIT 1)
		ORDER BY created_at,id LIMIT $1)`, count-limit+1)
	return err
}
