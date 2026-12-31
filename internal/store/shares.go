package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type creatorKey struct{}

// WithCreator names who creates device codes, sign-in challenges and OAuth
// clients in ctx. The name must not reveal a network address. It may have three
// parts with dots between them, from the largest group of senders to the
// smallest.
func WithCreator(ctx context.Context, creator string) context.Context {
	return context.WithValue(ctx, creatorKey{}, creator)
}

func creatorOf(ctx context.Context) string {
	creator, _ := ctx.Value(creatorKey{}).(string)
	return creator
}

// makeRoom keeps a table that anyone can fill at its limit. When it is full, the
// largest group of senders loses a row, inside it the largest smaller group, and
// so on down to the oldest row of one sender. A crowd therefore only pushes out
// its own rows, whichever size its network has. removable limits which rows
// count and may go. The caller holds the lock of the table, and table and
// removable are constants.
func makeRoom(ctx context.Context, tx pgx.Tx, table, removable string, limit int) error {
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE "+removable).Scan(&count); err != nil || count < limit {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE id IN (
		SELECT id FROM (SELECT id,created_at,creator,split_part(creator,'.',1) a,split_part(creator,'.',2) b FROM `+table+` WHERE `+removable+`) r
		WINDOW large AS (PARTITION BY a),middle AS (PARTITION BY a,b),small AS (PARTITION BY creator)
		ORDER BY count(*) OVER large DESC,min(created_at) OVER large,a,
			count(*) OVER middle DESC,min(created_at) OVER middle,b,
			count(*) OVER small DESC,min(created_at) OVER small,creator,created_at,id LIMIT $1)`, count-limit+1)
	return err
}
