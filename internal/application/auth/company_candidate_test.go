package auth

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

type candidateStoreStub struct {
	proposalHash    []byte
	consumed        bool
	account, person uuid.UUID
}

func (s *candidateStoreStub) ProposeCompanyCandidate(_ context.Context, _ []byte, _ AuthenticatedSession, _ uuid.UUID, _, _ string, hash []byte, _ int) (uuid.UUID, error) {
	s.proposalHash = append([]byte(nil), hash...)
	return uuid.New(), nil
}
func (s *candidateStoreStub) ConsumeCompanyCandidate(_ context.Context, hash []byte, _ string, _ json.RawMessage, _, _, _ uuid.UUID) (uuid.UUID, uuid.UUID, error) {
	if s.consumed || string(hash) != string(s.proposalHash) {
		return uuid.Nil, uuid.Nil, ErrInvalidInput
	}
	s.consumed = true
	return s.account, s.person, nil
}

func TestCompanyCandidateIssueAndConsume(t *testing.T) {
	store := &candidateStoreStub{account: uuid.New(), person: uuid.New()}
	service, err := NewCompanyCandidateService(store)
	if err != nil {
		t.Fatal(err)
	}
	session := AuthenticatedSession{ID: uuid.New(), UserAccountID: uuid.New(), PersonID: uuid.New(), SessionPolicy: AdministrativeSession}
	issued, err := service.Issue(context.Background(), make([]byte, 32), session, uuid.New(), "Candidate@Example.test", "Candidate", 300)
	if err != nil || len(issued.Token) != 32 || string(store.proposalHash) != string(HashSessionToken(issued.Token)) {
		t.Fatalf("issue=%+v err=%v", issued, err)
	}
	account, person, err := service.Consume(context.Background(), issued.Token, "candidate chooses this password")
	if err != nil || account != store.account || person != store.person {
		t.Fatalf("consume=%v %v %v", account, person, err)
	}
	if _, _, err := service.Consume(context.Background(), issued.Token, "candidate chooses this password"); err == nil {
		t.Fatal("replay succeeded")
	}
}
