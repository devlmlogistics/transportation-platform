package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"transportation-platform/internal/platform/postgres"
	"transportation-platform/internal/platform/tenancy"
)

const driverManagePermission = "driver.manage"

func (s *Service) grantDriverManagement(ctx context.Context, principal postgres.Principal, input PermissionGrantInput) error {
	request := postgres.AuthorizationRequest{
		Principal: principal, ScopeType: "COMPANY", CompanyID: input.CompanyID,
		PermissionCode: "permission.grant.manage",
	}
	deny := func(reason postgres.DeniedReasonCode, policyReason string) error {
		details, err := json.Marshal(map[string]string{
			"permission_code": driverManagePermission, "target_person_id": input.PersonID.String(),
			"policy_reason": policyReason,
		})
		if err != nil {
			return err
		}
		event, err := postgres.NewDeniedAttempt(uuid.New(), principal, request,
			"permission.grant.create", "permission_grant", reason, nil, nil, details)
		if err != nil {
			return fmt.Errorf("build driver grant denial: %w", err)
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := postgres.RecordDeniedAttempt(auditCtx, s.Pool, event); err != nil {
			return fmt.Errorf("record driver grant denial: %w", err)
		}
		return ErrForbidden
	}

	if input.CompanyScopeMismatch || input.ScopeType != "COMPANY" || input.CompanyOperationID != nil ||
		input.CompanyID == nil || *input.CompanyID == uuid.Nil {
		return deny(postgres.DeniedReasonScopeInvalid, "company_scope_required")
	}
	if principal.PersonID == input.PersonID {
		return deny(postgres.DeniedReasonResourceDenied, "self_assignment")
	}
	if input.PersonID == uuid.Nil {
		return ErrInvalidInput
	}
	companyID := *input.CompanyID
	var policyReason string
	decision, err := postgres.WithAuthorizedTenantTx(ctx, s.Pool, tenancy.Tenant(companyID), request,
		func(ctx context.Context, tx pgx.Tx) error {
			// The general evaluator has checked the active account and exact
			// company membership and permission in this transaction.
			var companyAdmin bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM platform.role_assignment ra
					JOIN platform.role r ON r.code = ra.role_code AND r.status = 'ACTIVE'
					WHERE ra.person_id = $1 AND ra.company_id = $2
					  AND ra.scope_type = 'COMPANY' AND ra.company_operation_id IS NULL
					  AND ra.role_code = 'COMPANY_ADMIN' AND ra.lifecycle_status = 'ACTIVE'
					  AND ra.valid_from <= clock_timestamp()
					  AND (ra.valid_until IS NULL OR ra.valid_until > clock_timestamp())
					FOR SHARE OF ra
				)
			`, principal.PersonID, companyID).Scan(&companyAdmin); err != nil {
				return err
			}
			if !companyAdmin {
				policyReason = "company_admin_required"
				return ErrForbidden
			}
			// Keep the exact memberships valid through the insert. Locks
			// prevent suspension or revocation from racing a successful grant.
			var memberships int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM (
					SELECT cm.id
					FROM platform.company_membership cm
					JOIN platform.company c ON c.id = cm.company_id AND c.status = 'ACTIVE'
					WHERE cm.company_id = $1 AND cm.person_id IN ($2, $3)
					  AND cm.status = 'ACTIVE' AND cm.valid_from <= clock_timestamp()
					  AND (cm.valid_until IS NULL OR cm.valid_until > clock_timestamp())
					ORDER BY cm.id
					FOR SHARE OF cm, c
				) AS memberships
			`, companyID, principal.PersonID, input.PersonID).Scan(&memberships); err != nil {
				return err
			}
			if memberships != 2 {
				policyReason = "active_memberships_required"
				return ErrForbidden
			}
			if err := ensureTargetScope(ctx, tx, input.PersonID, "COMPANY", &companyID, nil); err != nil {
				if errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) {
					policyReason = "target_membership_required"
					return ErrForbidden
				}
				return err
			}
			var grantAuthority bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM platform.permission p
					JOIN platform.permission_scope ps ON ps.permission_code = p.code AND ps.scope_type = 'COMPANY'
					WHERE p.code = 'permission.grant.manage' AND p.status = 'ACTIVE'
				) AND (
					EXISTS (
						SELECT 1 FROM platform.role_assignment ra
						JOIN platform.role r ON r.code = ra.role_code AND r.status = 'ACTIVE'
						JOIN platform.role_permission rp ON rp.role_code = ra.role_code
						WHERE ra.person_id = $1 AND ra.company_id = $2 AND ra.scope_type = 'COMPANY'
						  AND ra.company_operation_id IS NULL AND rp.permission_code = 'permission.grant.manage'
						  AND ra.lifecycle_status = 'ACTIVE' AND ra.valid_from <= clock_timestamp()
						  AND (ra.valid_until IS NULL OR ra.valid_until > clock_timestamp())
						FOR SHARE OF ra
					) OR EXISTS (
						SELECT 1 FROM platform.permission_grant pg
						WHERE pg.person_id = $1 AND pg.company_id = $2 AND pg.scope_type = 'COMPANY'
						  AND pg.company_operation_id IS NULL AND pg.permission_code = 'permission.grant.manage'
						  AND pg.lifecycle_status = 'ACTIVE' AND pg.valid_from <= clock_timestamp()
						  AND (pg.valid_until IS NULL OR pg.valid_until > clock_timestamp())
						FOR SHARE OF pg
					)
				)
			`, principal.PersonID, companyID).Scan(&grantAuthority); err != nil {
				return err
			}
			if !grantAuthority {
				policyReason = "grant_authority_required"
				return ErrForbidden
			}
			var steppedUp bool
			if err := tx.QueryRow(ctx, `SELECT platform.verify_driver_manage_step_up($1,$2,$3,$4)`,
				principal.SessionTokenHash, principal.SessionID, principal.UserAccountID, principal.PersonID,
			).Scan(&steppedUp); err != nil {
				return err
			}
			if !steppedUp {
				policyReason = "step_up_required"
				return ErrForbidden
			}

			if input.ValidFrom.IsZero() {
				input.ValidFrom = s.now()
			}
			grantID := uuid.New()
			if err := postgres.CreatePermissionGrant(ctx, tx, postgres.PermissionGrantRecord{
				ID: grantID, PersonID: input.PersonID, PermissionCode: driverManagePermission,
				ScopeType: "COMPANY", CompanyID: &companyID, ValidFrom: input.ValidFrom,
				ValidUntil: input.ValidUntil, GrantedByAccountID: ptrUUID(principal.UserAccountID),
			}); err != nil {
				return err
			}
			details, err := json.Marshal(map[string]string{
				"permission_code": driverManagePermission, "target_person_id": input.PersonID.String(),
				"scope_type": "COMPANY",
			})
			if err != nil {
				return err
			}
			grantResource := grantID.String()
			return postgres.WriteAuditEvent(ctx, tx, postgres.AuditEvent{
				ID: uuid.New(), ActorUserAccountID: ptrUUID(principal.UserAccountID), CompanyID: &companyID,
				Action: "permission.grant.create", ResourceType: "permission_grant",
				ResourceID: &grantResource, Details: details,
			})
		})
	// The transaction has already ended before recording a policy denial.
	if errors.Is(err, ErrForbidden) {
		return deny(postgres.DeniedReasonResourceDenied, policyReason)
	}
	if err != nil {
		return mapDatabaseError(err)
	}
	if !decision.Allowed {
		if decision.ReasonCode == "step_up_required" {
			return deny(postgres.DeniedReasonResourceDenied, "step_up_required")
		}
		return deny(postgres.DeniedReasonCode(decision.ReasonCode), "authorization_denied")
	}
	return nil
}
