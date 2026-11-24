package postgres

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"transportation-platform/internal/application/drayage"
)

type DrayageStore struct{ Pool *pgxpool.Pool }

func (r DrayageStore) Execute(ctx context.Context, token []byte, action string, input drayage.Input) ([]byte, error) {
	if r.Pool == nil || len(token) != 32 {
		return nil, errors.New("drayage store unavailable")
	}
	hash := sha256.Sum256(token)
	var data []byte
	var key any
	if action == "create" {
		key = input.Key
	}
	err := r.Pool.QueryRow(ctx, `SELECT platform.drayage_movements($1,$2,$3,$4,$5,$6)`, hash[:], action, key, input.Type, input.Container, input.Observations).Scan(&data)
	return data, err
}
