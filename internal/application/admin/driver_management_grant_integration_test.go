package admin

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"transportation-platform/internal/platform/postgres"
	"transportation-platform/internal/platform/tenancy"
)

func testDriverManagementGrant(t *testing.T, ctx context.Context, pool *pgxpool.Pool, db *sql.DB, fixture adminFixture) {
	t.Helper()
	service := NewService(pool)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	newPrincipal := func(steppedUp bool) postgres.Principal {
		t.Helper()
		id := uuid.New()
		hash := sha256.Sum256([]byte(uuid.NewString()))
		exec(`INSERT INTO platform.auth_session(id,user_account_id,token_hash,created_at,last_seen_at,
			idle_expires_at,absolute_expires_at,session_epoch)
			SELECT $1,id,$2,now()-interval '10 minutes',now(),now()+interval '30 minutes',
				now()+interval '1 hour',session_epoch
			FROM platform.user_account WHERE id=$3`, id, hash[:], fixture.UserAAdmin)
		if steppedUp {
			credentialID := uuid.New()
			exec(`INSERT INTO platform.authenticator_credential(id,user_account_id,credential_id,public_key)
				VALUES($1,$2,$3,$4)`, credentialID, fixture.UserAAdmin, uuidBytes(), []byte{1})
			exec(`UPDATE platform.auth_session SET authentication_level='WEBAUTHN_STEP_UP',
				step_up_expires_at=now()+interval '5 minutes',step_up_credential_id=$1 WHERE id=$2`, credentialID, id)
		}
		return postgres.Principal{
			UserAccountID: fixture.UserAAdmin, PersonID: fixture.PersonAAdmin, Active: true,
			SessionID: id, SessionTokenHash: hash[:], SessionPolicy: "ADMINISTRATIVE",
			AuthenticationLevel: "WEBAUTHN_STEP_UP", // Never accepted as the proof.
		}
	}

	principal := newPrincipal(true)
	input := PermissionGrantInput{
		PersonID: fixture.PersonATarget, CompanyID: &fixture.CompanyA,
		ScopeType: "COMPANY", PermissionCode: driverManagePermission,
	}
	countGrants := func() int {
		t.Helper()
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.permission_grant WHERE permission_code='driver.manage'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	assertDenied := func(t *testing.T, actor postgres.Principal, request PermissionGrantInput, reason string) {
		t.Helper()
		countDenials := func() int {
			t.Helper()
			var count int
			err := db.QueryRowContext(ctx, `
				SELECT count(*) FROM platform.admin_denied_attempt
				WHERE actor_user_account_id=$1 AND requested_company_id=$2
				  AND action='permission.grant.create' AND details->>'permission_code'='driver.manage'
				  AND details->>'target_person_id'=$3 AND details->>'policy_reason'=$4
			`, actor.UserAccountID, request.CompanyID, request.PersonID.String(), reason).Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count
		}
		before := countDenials()
		if err := service.GrantPermission(ctx, actor, request); !errors.Is(err, ErrForbidden) {
			t.Fatalf("expected denial for %s: %v", reason, err)
		}
		if countDenials() != before+1 || countGrants() != 0 {
			t.Fatalf("denial %s did not leave only its independent audit", reason)
		}
	}

	t.Run("session_binding_and_expiry", func(t *testing.T) {
		passwordOnly := newPrincipal(false)
		assertDenied(t, passwordOnly, input, "step_up_required")
		swapped := passwordOnly
		swapped.SessionID = principal.SessionID
		assertDenied(t, swapped, input, "step_up_required")
		expired := newPrincipal(true)
		exec(`UPDATE platform.auth_session SET step_up_expires_at=now()-interval '1 minute' WHERE id=$1`, expired.SessionID)
		assertDenied(t, expired, input, "step_up_required")
		revoked := newPrincipal(true)
		exec(`UPDATE platform.authenticator_credential SET status='REVOKED',revoked_at=now()
			WHERE id=(SELECT step_up_credential_id FROM platform.auth_session WHERE id=$1)`, revoked.SessionID)
		assertDenied(t, revoked, input, "step_up_required")
	})
	t.Run("company_scope_only", func(t *testing.T) {
		wrong := input
		wrong.CompanyID = &fixture.CompanyB
		assertDenied(t, principal, wrong, "authorization_denied")
		wrong = input
		wrong.PersonID = fixture.PersonBAdmin
		assertDenied(t, principal, wrong, "active_memberships_required")
		for _, scope := range []string{"OPERATION", "PLATFORM"} {
			wrong = input
			wrong.ScopeType = scope
			assertDenied(t, principal, wrong, "company_scope_required")
		}
		wrong = input
		wrong.CompanyScopeMismatch = true
		assertDenied(t, principal, wrong, "company_scope_required")
		wrong = input
		wrong.PersonID = principal.PersonID
		assertDenied(t, principal, wrong, "self_assignment")
	})
	t.Run("independent_role_and_permission", func(t *testing.T) {
		exec(`DELETE FROM platform.role_permission WHERE role_code='COMPANY_ADMIN' AND permission_code='permission.grant.manage'`)
		assertDenied(t, principal, input, "authorization_denied")
		exec(`INSERT INTO platform.role_permission(role_code,permission_code) VALUES('COMPANY_ADMIN','permission.grant.manage')`)
		direct := uuid.New()
		exec(`INSERT INTO platform.permission_grant(id,person_id,permission_code,scope_type,company_id)
			VALUES($1,$2,'permission.grant.manage','COMPANY',$3)`, direct, fixture.PersonAAdmin, fixture.CompanyA)
		exec(`UPDATE platform.role_assignment SET lifecycle_status='REVOKED',revoked_at=now()
			WHERE person_id=$1 AND role_code='COMPANY_ADMIN'`, fixture.PersonAAdmin)
		assertDenied(t, principal, input, "company_admin_required")
		exec(`UPDATE platform.role_assignment SET lifecycle_status='ACTIVE',revoked_at=NULL
			WHERE person_id=$1 AND role_code='COMPANY_ADMIN'`, fixture.PersonAAdmin)
		exec(`DELETE FROM platform.permission_grant WHERE id=$1`, direct)
		other := input
		other.PermissionCode = "role.assignment.manage"
		if err := service.GrantPermission(ctx, principal, other); !errors.Is(err, ErrForbidden) {
			t.Fatalf("unrelated management permission became delegable: %v", err)
		}
	})
	t.Run("suspended_memberships", func(t *testing.T) {
		for _, person := range []uuid.UUID{fixture.PersonAAdmin, fixture.PersonATarget} {
			exec(`UPDATE platform.company_membership SET status='SUSPENDED' WHERE company_id=$1 AND person_id=$2`, fixture.CompanyA, person)
			reason := "authorization_denied"
			if person == fixture.PersonATarget {
				reason = "active_memberships_required"
			}
			assertDenied(t, principal, input, reason)
			exec(`UPDATE platform.company_membership SET status='ACTIVE' WHERE company_id=$1 AND person_id=$2`, fixture.CompanyA, person)
		}
	})
	t.Run("audit_failure_rolls_back_grant", func(t *testing.T) {
		exec(`CREATE FUNCTION platform.reject_synthetic_driver_grant_audit() RETURNS trigger
			LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic audit failure'; END $$`)
		exec(`CREATE TRIGGER reject_synthetic_driver_grant_audit BEFORE INSERT ON platform.admin_audit_event
			FOR EACH ROW WHEN (NEW.details->>'permission_code' = 'driver.manage')
			EXECUTE FUNCTION platform.reject_synthetic_driver_grant_audit()`)
		defer exec(`DROP TRIGGER reject_synthetic_driver_grant_audit ON platform.admin_audit_event`)
		if err := service.GrantPermission(ctx, principal, input); err == nil ||
			!strings.Contains(err.Error(), "synthetic audit failure") || countGrants() != 0 {
			t.Fatalf("failed audit did not roll back the grant: %v", err)
		}
	})
	t.Run("concurrent_grant_and_audit", func(t *testing.T) {
		results := make(chan error, 2)
		var group sync.WaitGroup
		for range 2 {
			group.Add(1)
			go func() {
				defer group.Done()
				results <- service.GrantPermission(ctx, principal, input)
			}()
		}
		group.Wait()
		close(results)
		successes, conflicts := 0, 0
		for err := range results {
			switch {
			case err == nil:
				successes++
			case errors.Is(err, ErrConflict):
				conflicts++
			default:
				t.Fatal(err)
			}
		}
		if successes != 1 || conflicts != 1 || countGrants() != 1 {
			t.Fatalf("concurrent grant successes=%d conflicts=%d grants=%d", successes, conflicts, countGrants())
		}
		var events int
		if err := db.QueryRowContext(ctx, `
			SELECT count(*) FROM platform.admin_audit_event a JOIN platform.permission_grant g ON g.id::text=a.resource_id
			WHERE a.actor_user_account_id=$1 AND a.company_id=$2 AND a.action='permission.grant.create'
			  AND a.details->>'target_person_id'=$3 AND a.details->>'permission_code'='driver.manage'
			  AND g.person_id=$3::uuid AND g.company_id=$2 AND g.scope_type='COMPANY'
		`, principal.UserAccountID, fixture.CompanyA, fixture.PersonATarget.String()).Scan(&events); err != nil || events != 1 {
			t.Fatalf("grant audit events=%d err=%v", events, err)
		}
		if err := postgres.WithTenantTx(ctx, pool, tenancy.Tenant(fixture.CompanyB), func(ctx context.Context, tx pgx.Tx) error {
			var visible int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM platform.permission_grant WHERE permission_code='driver.manage'`).Scan(&visible); err != nil {
				return err
			}
			if visible != 0 {
				t.Errorf("company B could see %d grants from A", visible)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("session_verifier_privileges", func(t *testing.T) {
		var runtimeCanRead, authCanExecute bool
		if err := db.QueryRowContext(ctx, `
			SELECT has_table_privilege('tp_runtime','platform.auth_session','SELECT'),
			       has_function_privilege('tp_auth_runtime','platform.verify_driver_manage_step_up(bytea,uuid,uuid,uuid)','EXECUTE')
		`).Scan(&runtimeCanRead, &authCanExecute); err != nil || runtimeCanRead || authCanExecute {
			t.Fatalf("unexpected session boundary privileges: runtime read=%v auth execute=%v err=%v", runtimeCanRead, authCanExecute, err)
		}
	})
}

func uuidBytes() []byte {
	id := uuid.New()
	return id[:]
}
