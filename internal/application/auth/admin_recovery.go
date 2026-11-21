package auth

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

var ErrAdminRecoveryInvalid = errors.New("administrative recovery is invalid or expired")

// AdminRecoveryStore must atomically validate and consume the authorization,
// insert the credential and return the existing identity. Implementations must
// reject expired or consumed authorizations and conflicting credentials.
type AdminRecoveryStore interface {
	ConsumeAdminRecovery(context.Context, []byte, string, json.RawMessage, uuid.UUID) (uuid.UUID, uuid.UUID, error)
}

type AdminRecoverySessionStore interface {
	AdminRecoverySessionAllowed(context.Context, []byte) (bool, error)
}

// RecoverySessionAllowed fails closed when the backing store does not expose
// the recovery boundary, including while a database migration is pending.
func (s *OnlineAuthService) RecoverySessionAllowed(ctx context.Context, token []byte) (bool, error) {
	if s == nil || s.Store == nil || len(token) != 32 {
		return false, ErrAdminRecoveryInvalid
	}
	store, ok := s.Store.(AdminRecoverySessionStore)
	if !ok {
		return false, ErrAdminRecoveryInvalid
	}
	return store.AdminRecoverySessionAllowed(ctx, HashSessionToken(token))
}

func (s *OnlineAuthService) AllowAdminRecoveryAttempt(ctx context.Context, remoteAddr string) (bool, error) {
	if s == nil || s.Store == nil {
		return false, ErrAdminRecoveryInvalid
	}
	return s.Store.ConsumeRateLimit(ctx, digestKey("admin-recovery", privacyIPPrefix(remoteAddr)), "ADMIN_RECOVERY_IP", 10, 60)
}

type AdminRecoveryService struct {
	store AdminRecoveryStore
}

func NewAdminRecoveryService(store AdminRecoveryStore) (*AdminRecoveryService, error) {
	if store == nil {
		return nil, errors.New("administrative recovery store is required")
	}
	return &AdminRecoveryService{store: store}, nil
}

// Consume never passes the recovery token or the holder's password to the
// store. The store is responsible for transactionally enforcing one-time use.
func (s *AdminRecoveryService) Consume(ctx context.Context, token []byte, password string) (uuid.UUID, uuid.UUID, error) {
	if s == nil || s.store == nil || len(token) != 32 {
		return uuid.Nil, uuid.Nil, ErrAdminRecoveryInvalid
	}
	passwordHash, parameters, err := HashPassword(password)
	if err != nil {
		return uuid.Nil, uuid.Nil, ErrAdminRecoveryInvalid
	}
	account, person, err := s.store.ConsumeAdminRecovery(ctx, HashSessionToken(token), passwordHash, parameters, uuid.New())
	if err != nil || account == uuid.Nil || person == uuid.Nil {
		return uuid.Nil, uuid.Nil, ErrAdminRecoveryInvalid
	}
	return account, person, nil
}
