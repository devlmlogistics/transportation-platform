package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
)

type CompanyCandidateStore interface {
	ProposeCompanyCandidate(context.Context, []byte, AuthenticatedSession, uuid.UUID, string, string, []byte, int) (uuid.UUID, error)
	ConsumeCompanyCandidate(context.Context, []byte, string, json.RawMessage, uuid.UUID, uuid.UUID, uuid.UUID) (uuid.UUID, uuid.UUID, error)
}

type CompanyCandidateService struct{ store CompanyCandidateStore }
type IssuedCompanyCandidate struct {
	ID    uuid.UUID
	Token []byte
}

func NewCompanyCandidateService(store CompanyCandidateStore) (*CompanyCandidateService, error) {
	if store == nil {
		return nil, errors.New("company candidate store is required")
	}
	return &CompanyCandidateService{store: store}, nil
}

func (s *CompanyCandidateService) Issue(ctx context.Context, sessionToken []byte, session AuthenticatedSession, company uuid.UUID, identifier, legalName string, seconds int) (IssuedCompanyCandidate, error) {
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	legalName = strings.TrimSpace(legalName)
	if s == nil || s.store == nil || len(sessionToken) != 32 || session.ID == uuid.Nil || session.UserAccountID == uuid.Nil || session.PersonID == uuid.Nil || session.SessionPolicy != AdministrativeSession || company == uuid.Nil || len(identifier) < 3 || len(identifier) > 320 || len(legalName) < 1 || len(legalName) > 240 || seconds < 1 || seconds > 600 {
		return IssuedCompanyCandidate{}, ErrInvalidInput
	}
	token, err := randomBytes(32)
	if err != nil {
		return IssuedCompanyCandidate{}, err
	}
	id, err := s.store.ProposeCompanyCandidate(ctx, HashSessionToken(sessionToken), session, company, identifier, legalName, HashSessionToken(token), seconds)
	if err != nil || id == uuid.Nil {
		return IssuedCompanyCandidate{}, ErrInvalidInput
	}
	return IssuedCompanyCandidate{ID: id, Token: token}, nil
}

func (s *CompanyCandidateService) Consume(ctx context.Context, token []byte, password string) (uuid.UUID, uuid.UUID, error) {
	if s == nil || s.store == nil || len(token) != 32 {
		return uuid.Nil, uuid.Nil, ErrInvitationInvalid
	}
	hash, parameters, err := HashPassword(password)
	if err != nil {
		return uuid.Nil, uuid.Nil, ErrInvitationInvalid
	}
	account, person, err := s.store.ConsumeCompanyCandidate(ctx, HashSessionToken(token), hash, parameters, uuid.New(), uuid.New(), uuid.New())
	if err != nil || account == uuid.Nil || person == uuid.Nil {
		return uuid.Nil, uuid.Nil, ErrInvitationInvalid
	}
	return account, person, nil
}
