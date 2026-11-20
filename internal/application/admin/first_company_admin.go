package admin

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"transportation-platform/internal/platform/postgres"
)

// ProposeFirstCompanyAdmin records the PLATFORM approval. The independent
// reviewer has a separate SQL boundary and cannot be represented by this API.
func (s *Service) ProposeFirstCompanyAdmin(ctx context.Context, principal postgres.Principal, companyID, targetAccountID uuid.UUID) (uuid.UUID, error) {
	if companyID == uuid.Nil || targetAccountID == uuid.Nil {
		return uuid.Nil, ErrInvalidInput
	}
	var requestID *uuid.UUID
	err := s.Pool.QueryRow(ctx, `SELECT platform.propose_first_company_admin($1,$2,$3,$4,$5,$6)`,
		principal.SessionTokenHash, principal.SessionID, principal.UserAccountID, principal.PersonID, companyID, targetAccountID,
	).Scan(&requestID)
	if err != nil {
		return uuid.Nil, mapDatabaseError(err)
	}
	if requestID != nil {
		return *requestID, nil
	}

	details, err := json.Marshal(map[string]string{"target_account_id": targetAccountID.String()})
	if err != nil {
		return uuid.Nil, err
	}
	event, err := postgres.NewDeniedAttempt(uuid.New(), principal, postgres.AuthorizationRequest{
		ScopeType: "COMPANY", CompanyID: &companyID,
	}, "first_company_admin.propose", "first_company_admin_request", postgres.DeniedReasonResourceDenied, nil, nil, details)
	if err != nil {
		return uuid.Nil, err
	}
	if err := postgres.RecordDeniedAttempt(ctx, s.Pool, event); err != nil {
		return uuid.Nil, err
	}
	return uuid.Nil, ErrForbidden
}
