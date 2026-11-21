package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
)

type recoveryTestStore struct {
	mu         sync.Mutex
	tokenHash  []byte
	consumed   bool
	storedHash string
	account    uuid.UUID
	person     uuid.UUID
	calls      int
}

func (s *recoveryTestStore) ConsumeAdminRecovery(_ context.Context, hash []byte, passwordHash string, parameters json.RawMessage, credentialID uuid.UUID) (uuid.UUID, uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.consumed || !bytes.Equal(hash, s.tokenHash) || credentialID == uuid.Nil || !json.Valid(parameters) {
		return uuid.Nil, uuid.Nil, errors.New("recovery rejected")
	}
	s.consumed = true
	s.storedHash = passwordHash
	return s.account, s.person, nil
}

func TestAdminRecoveryConsume(t *testing.T) {
	token := bytes.Repeat([]byte{0x37}, 32)
	store := &recoveryTestStore{tokenHash: HashSessionToken(token), account: uuid.New(), person: uuid.New()}
	service, err := NewAdminRecoveryService(store)
	if err != nil {
		t.Fatal(err)
	}
	password := "a password selected by the account holder"
	account, person, err := service.Consume(context.Background(), token, password)
	if err != nil || account != store.account || person != store.person {
		t.Fatalf("consume recovery = (%v, %v, %v)", account, person, err)
	}
	if store.storedHash == password {
		t.Fatal("store received plaintext password")
	}
	valid, err := VerifyPassword(password, store.storedHash)
	if err != nil || !valid {
		t.Fatalf("holder password does not verify: valid=%v err=%v", valid, err)
	}
	if _, _, err := service.Consume(context.Background(), token, password); !errors.Is(err, ErrAdminRecoveryInvalid) {
		t.Fatalf("replayed token: %v", err)
	}
}

func TestAdminRecoveryRejectsInvalidInput(t *testing.T) {
	store := &recoveryTestStore{tokenHash: HashSessionToken(bytes.Repeat([]byte{1}, 32)), account: uuid.New(), person: uuid.New()}
	service, err := NewAdminRecoveryService(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		token    []byte
		password string
	}{
		{name: "short token", token: []byte{1}, password: "a sufficiently long password"},
		{name: "weak password", token: bytes.Repeat([]byte{1}, 32), password: "weak"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := service.Consume(context.Background(), tc.token, tc.password); !errors.Is(err, ErrAdminRecoveryInvalid) {
				t.Fatalf("invalid input: %v", err)
			}
		})
	}
	if store.calls != 0 || store.consumed {
		t.Fatalf("invalid input reached store: calls=%d consumed=%v", store.calls, store.consumed)
	}
}
