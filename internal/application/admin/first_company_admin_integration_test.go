package admin

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"transportation-platform/internal/application/auth"
	"transportation-platform/internal/platform/postgres"
	"transportation-platform/internal/platform/testdb"
)

func testFirstCompanyAdmin(t *testing.T, ctx context.Context, runtime *pgxpool.Pool, db *sql.DB, harness *testdb.Harness, foreignCompany uuid.UUID) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	company := uuid.New()
	exec(`INSERT INTO platform.company(id,slug,legal_name) VALUES($1,'initial-admin-test','Initial Admin Test')`, company)

	type identity struct {
		person, account      uuid.UUID
		identifier, password string
		credential           []byte
		key                  *ecdsa.PrivateKey
	}
	newIdentity := func(identifier string) identity {
		t.Helper()
		i := identity{person: uuid.New(), account: uuid.New(), identifier: identifier, password: uuid.NewString(), credential: uuidBytes()}
		var err error
		i.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	seed := func(identifier string, withPasskey bool) identity {
		t.Helper()
		i := newIdentity(identifier)
		publicKey, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: i.key.X.FillBytes(make([]byte, 32)), -3: i.key.Y.FillBytes(make([]byte, 32))})
		if err != nil {
			t.Fatal(err)
		}
		hash, params, err := auth.HashPassword(i.password)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO platform.person(id,legal_name) VALUES($1,$2)`, i.person, identifier)
		exec(`INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, i.account, i.person)
		exec(`INSERT INTO platform.login_identifier(id,user_account_id,normalized_identifier) VALUES($1,$2,$3)`, uuid.New(), i.account, identifier)
		exec(`INSERT INTO platform.password_credential(id,user_account_id,purpose,password_hash,kdf_name,kdf_parameters)
			VALUES($1,$2,'LOGIN',$3,'argon2id',$4)`, uuid.New(), i.account, hash, params)
		if withPasskey {
			exec(`INSERT INTO platform.authenticator_credential(id,user_account_id,credential_id,public_key)
				VALUES($1,$2,$3,$4)`, uuid.New(), i.account, i.credential, publicKey)
		}
		return i
	}
	platformAdmin := newIdentity("initial-proposer@example.test")
	exec(`INSERT INTO platform.person(id,legal_name) VALUES($1,$2)`, platformAdmin.person, platformAdmin.identifier)
	exec(`INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, platformAdmin.account, platformAdmin.person)
	candidate := newIdentity("initial-operator@example.test")
	supervisor := seed("initial-supervisor@example.test", true)
	exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type)
		VALUES($1,$2,'GLOBAL_ADMIN','PLATFORM')`, uuid.New(), platformAdmin.person)
	for _, i := range []identity{supervisor} {
		exec(`INSERT INTO platform.company_membership(id,company_id,person_id,status) VALUES($1,$2,$3,'ACTIVE')`, uuid.New(), company, i.person)
	}
	operation := uuid.New()
	exec(`INSERT INTO platform.company_operation(id,company_id,operation_type_code,status)
		VALUES($1,$2,'DRAYAGE','ACTIVE')`, operation, company)
	exec(`INSERT INTO platform.operation_membership(id,company_id,company_operation_id,person_id)
		VALUES($1,$2,$3,$4)`, uuid.New(), company, operation, supervisor.person)
	exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type,company_id,company_operation_id)
		VALUES($1,$2,'SUPERVISOR','OPERATION',$3,$4)`, uuid.New(), supervisor.person, company, operation)
	// Existing drivers are synthetic fixtures, not created by the recovery
	// scenario. Compare their complete relevant rows after the entire flow.
	existingDrivers := []identity{seed("existing-driver-one@example.test", false), seed("existing-driver-two@example.test", false)}
	for _, existing := range existingDrivers {
		exec(`INSERT INTO platform.driver_profile(id,person_id) VALUES($1,$2)`, uuid.New(), existing.person)
		exec(`INSERT INTO platform.company_membership(id,company_id,person_id,status) VALUES($1,$2,$3,'ACTIVE')`, uuid.New(), company, existing.person)
		exec(`INSERT INTO platform.operation_membership(id,company_id,company_operation_id,person_id,status) VALUES($1,$2,$3,$4,'ACTIVE')`, uuid.New(), company, operation, existing.person)
		exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type,company_id,company_operation_id) VALUES($1,$2,'DRIVER','OPERATION',$3,$4)`, uuid.New(), existing.person, company, operation)
	}
	driverSnapshot := func(person uuid.UUID) string {
		t.Helper()
		var snapshot string
		err := db.QueryRowContext(ctx, `SELECT jsonb_build_object(
			'person',to_jsonb(p),'account',to_jsonb(u),'profile',to_jsonb(dp),
			'company_membership',to_jsonb(cm),'operation_membership',to_jsonb(om),
			'role_assignment',to_jsonb(ra),'login_identifier',to_jsonb(li),'password_credential',to_jsonb(pc))::text
			FROM platform.person p JOIN platform.user_account u ON u.person_id=p.id
			JOIN platform.driver_profile dp ON dp.person_id=p.id
			JOIN platform.company_membership cm ON cm.person_id=p.id AND cm.company_id=$2
			JOIN platform.operation_membership om ON om.person_id=p.id AND om.company_operation_id=$3
			JOIN platform.role_assignment ra ON ra.person_id=p.id AND ra.role_code='DRIVER'
			JOIN platform.login_identifier li ON li.user_account_id=u.id
			JOIN platform.password_credential pc ON pc.user_account_id=u.id AND pc.purpose='LOGIN'
			WHERE p.id=$1`, person, company, operation).Scan(&snapshot)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	beforeDrivers := make(map[uuid.UUID]string, len(existingDrivers))
	for _, existing := range existingDrivers {
		beforeDrivers[existing.person] = driverSnapshot(existing.person)
	}

	openPool := func(dsn string) *pgxpool.Pool {
		t.Helper()
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	repository, err := postgres.NewOnlineAuthRepository(runtime, openPool(harness.AuthDSN), openPool(harness.DriverAuthDSN))
	if err != nil {
		t.Fatal(err)
	}
	online, err := auth.NewOnlineAuthService(repository)
	if err != nil {
		t.Fatal(err)
	}
	web, err := auth.NewWebAuthnService(repository, auth.WebAuthnConfig{
		RPID: "localhost", RPDisplayName: "Test", RPOrigins: []string{"http://localhost:8080"},
	})
	if err != nil {
		t.Fatal(err)
	}
	login := func(i identity) auth.LoginResult {
		t.Helper()
		result, err := online.Login(ctx, i.identifier, i.password, "192.0.2.10:5432", "synthetic first administrator")
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	stepUp := func(i identity, login auth.LoginResult) postgres.Principal {
		t.Helper()
		session, err := online.ResolveSession(ctx, login.Token)
		if err != nil {
			t.Fatal(err)
		}
		challenge, options, err := web.BeginStepUp(ctx, login.Token, session)
		if err != nil {
			t.Fatal(err)
		}
		payload := firstAdminAssertion(t, options.Response.Challenge.String(), i.credential, i.key)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/step-up/finish", bytes.NewReader(payload))
		if _, err := web.FinishStepUp(ctx, login.Token, session, challenge, req); err != nil {
			t.Fatal(err)
		}
		return postgres.Principal{UserAccountID: session.UserAccountID, PersonID: session.PersonID, Active: true,
			SessionID: session.ID, SessionTokenHash: auth.HashSessionToken(login.Token)}
	}
	register := func(i identity, token []byte, session auth.AuthenticatedSession, deviceRequest *uuid.UUID) {
		t.Helper()
		challenge, options, err := web.BeginRegistration(ctx, token, session, "synthetic passkey", deviceRequest)
		if err != nil {
			t.Fatalf("begin registration: %v", err)
		}
		payload := firstAdminRegistration(t, options.Response.Challenge.String(), i.credential, i.key)
		finish := func() error {
			return web.FinishRegistration(ctx, token, session, challenge,
				httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/registration/finish", bytes.NewReader(payload)), "synthetic passkey")
		}
		if err := finish(); err != nil {
			t.Fatalf("finish registration: %v", err)
		}
		var credentialStatus, challengeStatus string
		if err := db.QueryRowContext(ctx, `SELECT ac.status,ch.status FROM platform.authenticator_credential ac
			JOIN platform.auth_challenge ch ON ch.id=$1 WHERE ac.user_account_id=$2 AND ac.credential_id=$3`, challenge, i.account, i.credential).Scan(&credentialStatus, &challengeStatus); err != nil || credentialStatus != "ACTIVE" || challengeStatus != "CONSUMED" {
			t.Fatalf("registration persistence: credential=%s challenge=%s err=%v", credentialStatus, challengeStatus, err)
		}
		if err := finish(); err == nil {
			t.Fatal("registration challenge replay succeeded")
		}
	}
	// Start with the existing GLOBAL_ADMIN identity and no credential. The two
	// operator logins and temporary function grants are confined to this test's
	// verified disposable PostgreSQL instance.
	// Exercise the complete recovery, candidate and first-admin flow with the
	// explicitly selected DEMO ceiling rather than merely checking the guard.
	exec(`UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'`)
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), `UPDATE platform.temporary_role_lifetime_policy SET mode='PRODUCTION' WHERE policy_key='default'`); err != nil {
			t.Error(err)
		}
	})
	ownerName := "tp_recovery_owner_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	recoveryReviewerName := "tp_recovery_review_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	recoveryApp := "tp_recovery_app_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	candidateApp := "tp_candidate_app_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	for _, name := range []string{ownerName, recoveryReviewerName, recoveryApp, candidateApp} {
		exec(fmt.Sprintf("CREATE ROLE %s LOGIN NOINHERIT VALID UNTIL '%s'", name, time.Now().UTC().Add(3*time.Hour+59*time.Minute).Format(time.RFC3339)))
		exec("GRANT USAGE ON SCHEMA platform TO " + name)
	}
	exec("GRANT EXECUTE ON FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer) TO " + ownerName)
	exec("GRANT EXECUTE ON FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text) TO " + recoveryReviewerName)
	exec(`GRANT EXECUTE ON FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) TO ` + recoveryApp)
	exec(`GRANT EXECUTE ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer) TO ` + candidateApp)
	exec(`GRANT EXECUTE ON FUNCTION platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) TO ` + candidateApp)
	operatorPool := func(name string) *pgxpool.Pool {
		t.Helper()
		cfg, err := pgxpool.ParseConfig(harness.RuntimeDSN)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.User = name
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	if err := repository.SetRecoveryPools(operatorPool(recoveryApp), operatorPool(candidateApp)); err != nil {
		t.Fatal(err)
	}
	ownerPool, recoveryReviewerPool := operatorPool(ownerName), operatorPool(recoveryReviewerName)
	recoveryToken := make([]byte, 32)
	if _, err := rand.Read(recoveryToken); err != nil {
		t.Fatal(err)
	}
	recoveryRequest := uuid.New()
	var proposed *uuid.UUID
	if err := ownerPool.QueryRow(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,$4,$5,$6,$7)`, recoveryRequest, platformAdmin.person, platformAdmin.account, platformAdmin.identifier, auth.HashSessionToken(recoveryToken), "SYNTHETIC-RECOVERY", 600).Scan(&proposed); err != nil || proposed == nil || *proposed != recoveryRequest {
		t.Fatalf("propose recovery: id=%v err=%v", proposed, err)
	}
	var approved bool
	if err := recoveryReviewerPool.QueryRow(ctx, `SELECT platform.confirm_admin_recovery($1,$2,$3,$4)`, recoveryRequest, platformAdmin.person, platformAdmin.account, "SYNTHETIC-RECOVERY").Scan(&approved); err != nil || !approved {
		t.Fatalf("approve recovery: approved=%v err=%v", approved, err)
	}
	recovery, err := auth.NewAdminRecoveryService(repository)
	if err != nil {
		t.Fatal(err)
	}
	accountID, personID, err := recovery.Consume(ctx, recoveryToken, platformAdmin.password)
	if err != nil || accountID != platformAdmin.account || personID != platformAdmin.person {
		t.Fatalf("consume recovery: account=%v person=%v err=%v", accountID, personID, err)
	}
	if _, _, err := recovery.Consume(ctx, recoveryToken, platformAdmin.password); err == nil {
		t.Fatal("recovery token replay succeeded")
	}
	adminLogin := login(platformAdmin)
	adminSession, err := online.ResolveSession(ctx, adminLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := online.RecoverySessionAllowed(ctx, adminLogin.Token); err != nil || allowed {
		t.Fatalf("password-only recovery allowed=%v err=%v", allowed, err)
	}
	register(platformAdmin, adminLogin.Token, adminSession, nil)
	if allowed, err := online.RecoverySessionAllowed(ctx, adminLogin.Token); err != nil || allowed {
		t.Fatalf("registration without step-up allowed=%v err=%v", allowed, err)
	}
	proposer := stepUp(platformAdmin, adminLogin)
	if allowed, err := online.RecoverySessionAllowed(ctx, adminLogin.Token); err != nil || !allowed {
		t.Fatalf("recovered step-up allowed=%v err=%v", allowed, err)
	}
	adminSession, err = online.ResolveSession(ctx, adminLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := auth.NewCompanyCandidateService(repository)
	if err != nil {
		t.Fatal(err)
	}
	issuedCandidate, err := candidates.Issue(ctx, adminLogin.Token, adminSession, company, candidate.identifier, "Synthetic Candidate", 600)
	if err != nil {
		t.Fatal(err)
	}
	candidate.account, candidate.person, err = candidates.Consume(ctx, issuedCandidate.Token, candidate.password)
	if err != nil {
		t.Fatal(err)
	}
	var candidateCredentials, candidateRoles int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM platform.authenticator_credential WHERE user_account_id=$1),(SELECT count(*) FROM platform.role_assignment WHERE person_id=$2)`, candidate.account, candidate.person).Scan(&candidateCredentials, &candidateRoles); err != nil || candidateCredentials != 0 || candidateRoles != 0 {
		t.Fatalf("candidate credentials=%d roles=%d err=%v", candidateCredentials, candidateRoles, err)
	}
	service := NewService(runtime)
	if _, err := service.ProposeFirstCompanyAdmin(ctx, proposer, company, candidate.account); !errors.Is(err, ErrForbidden) {
		t.Fatalf("candidate without passkey was eligible: %v", err)
	}
	candidateLogin := login(candidate)
	candidateSession, err := online.ResolveSession(ctx, candidateLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	register(candidate, candidateLogin.Token, candidateSession, nil)
	passwordOnly := login(platformAdmin)
	withoutStepUp := proposer
	withoutStepUp.SessionID = passwordOnly.Session.ID
	withoutStepUp.SessionTokenHash = auth.HashSessionToken(passwordOnly.Token)
	if _, err := service.ProposeFirstCompanyAdmin(ctx, withoutStepUp, company, candidate.account); !errors.Is(err, ErrForbidden) {
		t.Fatalf("platform administrator proposed without step-up: %v", err)
	}
	supervisorLogin := login(supervisor)
	supervisorPrincipal := stepUp(supervisor, supervisorLogin)
	input := PermissionGrantInput{PersonID: supervisor.person, PermissionCode: "driver.manage", ScopeType: "COMPANY", CompanyID: &company}
	if err := service.GrantPermission(ctx, supervisorPrincipal, input); !errors.Is(err, ErrForbidden) {
		t.Fatalf("supervisor self grant: %v", err)
	}
	if _, err := service.ProposeFirstCompanyAdmin(ctx, supervisorPrincipal, company, candidate.account); !errors.Is(err, ErrForbidden) {
		t.Fatalf("supervisor could propose an administrator: %v", err)
	}
	if _, err := service.ProposeFirstCompanyAdmin(ctx, proposer, foreignCompany, candidate.account); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-company proposal: %v", err)
	}
	management := auth.DriverManagementService{Store: repository}
	result, err := management.Manage(ctx, supervisorLogin.Token, company, "list", auth.DriverManagementInput{}, uuid.Nil)
	if err != nil || result.Status != "FORBIDDEN" {
		t.Fatalf("supervisor before grant: %s %v", result.Status, err)
	}
	requestID, err := service.ProposeFirstCompanyAdmin(ctx, proposer, company, candidate.account)
	if err != nil {
		t.Fatal(err)
	}
	retryID, err := service.ProposeFirstCompanyAdmin(ctx, proposer, company, candidate.account)
	if err != nil || retryID != requestID {
		t.Fatal("proposal retry did not preserve the request")
	}
	var roleCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.role_assignment WHERE company_id=$1 AND role_code='COMPANY_ADMIN'`, company).Scan(&roleCount); err != nil || roleCount != 0 {
		t.Fatalf("proposal alone created authority: %d %v", roleCount, err)
	}
	if _, err := runtime.Exec(ctx, `SELECT platform.confirm_first_company_admin($1,$2,$3)`, requestID, company, candidate.account); err == nil {
		t.Fatal("runtime acted as independent reviewer")
	}
	var forcedRLS bool
	if err := db.QueryRowContext(ctx, `SELECT relrowsecurity AND relforcerowsecurity FROM pg_class
		WHERE oid = 'platform.first_company_admin_request'::regclass`).Scan(&forcedRLS); err != nil || !forcedRLS {
		t.Fatalf("first admin ledger does not enforce RLS: %t %v", forcedRLS, err)
	}
	if _, err := runtime.Exec(ctx, `SELECT id FROM platform.first_company_admin_request`); err == nil {
		t.Fatal("runtime gained direct access to requests")
	}

	reviewerName := "tp_first_admin_review_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	validUntil := time.Now().UTC().Add(3*time.Hour + 59*time.Minute).Format(time.RFC3339)
	exec(fmt.Sprintf("CREATE ROLE %s LOGIN NOINHERIT VALID UNTIL '%s'", reviewerName, validUntil))
	exec("GRANT USAGE ON SCHEMA platform TO " + reviewerName)
	exec("GRANT EXECUTE ON FUNCTION platform.confirm_first_company_admin(uuid,uuid,uuid) TO " + reviewerName)
	cfg, err := pgxpool.ParseConfig(harness.RuntimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = reviewerName
	reviewer, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reviewer.Close()
	confirm := func(request, companyID, target uuid.UUID) (*uuid.UUID, error) {
		var id *uuid.UUID
		err := reviewer.QueryRow(ctx, `SELECT platform.confirm_first_company_admin($1,$2,$3)`, request, companyID, target).Scan(&id)
		return id, err
	}
	if _, err := reviewer.Exec(ctx, `SELECT id FROM platform.first_company_admin_request`); err == nil {
		t.Fatal("reviewer gained direct access to requests")
	}
	if id, err := confirm(requestID, company, supervisor.account); err != nil || id != nil {
		t.Fatalf("reviewer substituted target: %v", err)
	}
	if id, err := confirm(requestID, foreignCompany, candidate.account); err != nil || id != nil {
		t.Fatalf("reviewer substituted company: %v", err)
	}
	exec(`UPDATE platform.company_membership SET status='SUSPENDED' WHERE company_id=$1 AND person_id=$2`, company, candidate.person)
	if id, err := confirm(requestID, company, candidate.account); err != nil || id != nil {
		t.Fatalf("reviewer approved suspended candidate: %v", err)
	}
	exec(`UPDATE platform.company_membership SET status='ACTIVE' WHERE company_id=$1 AND person_id=$2`, company, candidate.person)
	exec(`UPDATE platform.first_company_admin_request SET created_at=now()-interval '10 minutes',
		expires_at=now()-interval '1 minute' WHERE id=$1`, requestID)
	if id, err := confirm(requestID, company, candidate.account); err != nil || id != nil {
		t.Fatalf("reviewer approved expired request: %v", err)
	}
	requestID, err = service.ProposeFirstCompanyAdmin(ctx, proposer, company, candidate.account)
	if err != nil {
		t.Fatal(err)
	}
	// Hold the exact proposal session row and observe a real PostgreSQL lock
	// wait before changing eligibility. Commit denials to verify their audit;
	// roll back unexpected grants so a failed regression cannot consume the setup.
	for _, scenario := range []string{"target_membership_revoked_while_waiting", "proposer_role_expired_while_waiting"} {
		t.Run(scenario, func(t *testing.T) {
			waitCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			var priorDenials int
			if err := db.QueryRowContext(waitCtx, `SELECT count(*) FROM platform.security_audit_event WHERE event_type='FIRST_COMPANY_ADMIN_CONFIRMED'
				AND outcome='DENIED' AND details->>'request_id'=$1::text AND reason_code='EXPIRED_OR_INELIGIBLE'`, requestID).Scan(&priorDenials); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := db.ExecContext(ctx, `UPDATE platform.company_membership SET status='ACTIVE' WHERE company_id=$1 AND person_id=$2`, company, candidate.person); err != nil {
					t.Error(err)
				}
				if _, err := db.ExecContext(ctx, `UPDATE platform.role_assignment SET valid_until=NULL WHERE person_id=$1 AND role_code='GLOBAL_ADMIN' AND scope_type='PLATFORM'`, platformAdmin.person); err != nil {
					t.Error(err)
				}
			})
			if scenario == "proposer_role_expired_while_waiting" {
				exec(`UPDATE platform.role_assignment SET valid_until=clock_timestamp()+interval '10 seconds'
					WHERE person_id=$1 AND role_code='GLOBAL_ADMIN' AND scope_type='PLATFORM'`, platformAdmin.person)
			}
			blocker, err := db.BeginTx(waitCtx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback()
			var blockerPID int
			if err := blocker.QueryRowContext(waitCtx, `SELECT pg_backend_pid() FROM platform.auth_session WHERE id=$1 FOR UPDATE`, proposer.SessionID).Scan(&blockerPID); err != nil {
				t.Fatal(err)
			}
			confirmation, err := reviewer.Begin(waitCtx)
			if err != nil {
				t.Fatal(err)
			}
			var confirmationPID int
			if err := confirmation.QueryRow(waitCtx, `SELECT pg_backend_pid()`).Scan(&confirmationPID); err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				id  *uuid.UUID
				err error
			}
			finished := make(chan outcome, 1)
			confirmationFinished := false
			go func() {
				var got outcome
				got.err = confirmation.QueryRow(waitCtx, `SELECT platform.confirm_first_company_admin($1,$2,$3)`, requestID, company, candidate.account).Scan(&got.id)
				finished <- got
			}()
			defer func() {
				_ = blocker.Rollback()
				cancel()
				if !confirmationFinished {
					<-finished
				}
				_ = confirmation.Rollback(context.Background())
			}()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				var blocked bool
				if err := db.QueryRowContext(waitCtx, `SELECT $1=ANY(pg_blocking_pids($2))`, blockerPID, confirmationPID).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case got := <-finished:
					confirmationFinished = true
					t.Fatalf("confirmation did not wait for proposal session: id=%v err=%v", got.id, got.err)
				case <-waitCtx.Done():
					t.Fatal("confirmation never reached the observed proposal-session lock wait")
				case <-ticker.C:
				}
			}
			if scenario == "target_membership_revoked_while_waiting" {
				if _, err := blocker.ExecContext(waitCtx, `UPDATE platform.company_membership SET status='SUSPENDED' WHERE company_id=$1 AND person_id=$2`, company, candidate.person); err != nil {
					t.Fatal(err)
				}
			} else {
				// Wait for the database's own expiry, not a guessed client sleep.
				if _, err := blocker.ExecContext(waitCtx, `SELECT pg_sleep(greatest(0,extract(epoch FROM (valid_until-clock_timestamp()))))
					FROM platform.role_assignment WHERE person_id=$1 AND role_code='GLOBAL_ADMIN' AND scope_type='PLATFORM'`, platformAdmin.person); err != nil {
					t.Fatal(err)
				}
			}
			if err := blocker.Commit(); err != nil {
				t.Fatal(err)
			}
			got := <-finished
			confirmationFinished = true
			if got.err != nil {
				t.Fatalf("confirmation failed instead of returning audited denial: %v", got.err)
			}
			if got.id != nil {
				t.Errorf("confirmation granted authority after %s: %s", scenario, *got.id)
				if err := confirmation.Rollback(waitCtx); err != nil {
					t.Fatal(err)
				}
			} else if err := confirmation.Commit(waitCtx); err != nil {
				t.Fatal(err)
			}
			var assignments, consumed, denial int
			if err := db.QueryRowContext(waitCtx, `SELECT
				(SELECT count(*) FROM platform.role_assignment WHERE company_id=$1 AND role_code='COMPANY_ADMIN'),
				(SELECT count(*) FROM platform.first_company_admin_request WHERE id=$2 AND assignment_id IS NOT NULL),
				(SELECT count(*) FROM platform.security_audit_event WHERE event_type='FIRST_COMPANY_ADMIN_CONFIRMED'
				 AND outcome='DENIED' AND details->>'request_id'=$2::text AND reason_code='EXPIRED_OR_INELIGIBLE')`, company, requestID).Scan(&assignments, &consumed, &denial); err != nil || assignments != 0 || consumed != 0 || denial != priorDenials+1 {
				t.Errorf("rejected confirmation state: assignments=%d consumed=%d denial=%d err=%v", assignments, consumed, denial, err)
			}
		})
	}
	exec(`CREATE FUNCTION platform.reject_synthetic_first_admin_audit() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic first admin audit failure'; END $$`)
	exec(`CREATE TRIGGER reject_synthetic_first_admin_audit BEFORE INSERT ON platform.security_audit_event
		FOR EACH ROW WHEN (NEW.event_type='FIRST_COMPANY_ADMIN_CONFIRMED' AND NEW.outcome='SUCCESS')
		EXECUTE FUNCTION platform.reject_synthetic_first_admin_audit()`)
	_, rollbackErr := confirm(requestID, company, candidate.account)
	exec(`DROP TRIGGER reject_synthetic_first_admin_audit ON platform.security_audit_event`)
	if rollbackErr == nil || !strings.Contains(rollbackErr.Error(), "synthetic first admin audit failure") {
		t.Fatalf("expected forced audit rollback: %v", rollbackErr)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.role_assignment WHERE company_id=$1 AND role_code='COMPANY_ADMIN'`, company).Scan(&roleCount); err != nil || roleCount != 0 {
		t.Fatalf("approval survived failed audit: %d %v", roleCount, err)
	}

	var group sync.WaitGroup
	assignments := make(chan uuid.UUID, 2)
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			id, err := confirm(requestID, company, candidate.account)
			if err != nil || id == nil {
				t.Errorf("independent approval failed: %v", err)
				return
			}
			assignments <- *id
		}()
	}
	group.Wait()
	close(assignments)
	var assignment uuid.UUID
	for id := range assignments {
		if assignment != uuid.Nil && assignment != id {
			t.Fatal("approval retries created different assignments")
		}
		assignment = id
	}
	if assignment == uuid.Nil {
		t.Fatal("no approved administrator")
	}
	if _, err := service.ProposeFirstCompanyAdmin(ctx, proposer, company, supervisor.account); !errors.Is(err, ErrForbidden) {
		t.Fatalf("initial provisioning was reusable: %v", err)
	}
	operatorLogin := login(candidate)
	operator := stepUp(candidate, operatorLogin)
	if err := service.GrantPermission(ctx, operator, input); err != nil {
		t.Fatal(err)
	}
	result, err = management.Manage(ctx, supervisorLogin.Token, company, "list", auth.DriverManagementInput{}, uuid.Nil)
	if err != nil || result.Status != "OK" {
		t.Fatalf("supervisor after grant: %s %v", result.Status, err)
	}
	result, err = management.Manage(ctx, supervisorLogin.Token, foreignCompany, "list", auth.DriverManagementInput{}, uuid.Nil)
	if err != nil || result.Status != "FORBIDDEN" {
		t.Fatalf("cross-company listing: %s %v", result.Status, err)
	}
	result, err = management.Manage(ctx, supervisorLogin.Token, company, "create", auth.DriverManagementInput{
		GivenName: "Synthetic", FamilyName: "Driver", Identifier: "first-admin-driver@example.test",
		Phone: "+56912345678", OperationIDs: []uuid.UUID{operation},
	}, uuid.New())
	if err != nil || result.Status != "CREATED" {
		t.Fatalf("driver registration: %s %v", result.Status, err)
	}
	if result.PersonID == nil {
		t.Fatal("driver creation returned no identity")
	}
	driver := identity{person: *result.PersonID, identifier: "first-admin-driver@example.test", credential: uuidBytes()}
	if err := db.QueryRowContext(ctx, `SELECT user_account_id FROM platform.login_identifier WHERE normalized_identifier=$1`, driver.identifier).Scan(&driver.account); err != nil {
		t.Fatal(err)
	}
	driver.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	invitations, err := auth.NewDriverEnrollmentInvitationService(repository)
	if err != nil {
		t.Fatal(err)
	}
	supervisorSession, err := online.ResolveSession(ctx, supervisorLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	invitation, err := invitations.Create(ctx, supervisorLogin.Token, supervisorSession, auth.DriverEnrollmentInvitationInput{
		PersonID: driver.person, CompanyID: company, CompanyOperationID: &operation, ExpiresSeconds: 600,
	})
	if err != nil {
		t.Fatalf("driver invitation: %v", err)
	}
	installationID := uuid.New()
	installationKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	consume := auth.DriverEnrollmentConsumeInput{Token: invitation.Token, ConfirmationCode: invitation.Code,
		InstallationID: installationID, InstallationPublicKey: elliptic.Marshal(elliptic.P256(), installationKey.X, installationKey.Y), KeyAlgorithm: "ECDSA_P256_SHA256"}
	activation, err := invitations.Consume(ctx, consume)
	if err != nil {
		t.Fatalf("driver invitation consumption: %v", err)
	}
	if _, err := invitations.Consume(ctx, consume); !errors.Is(err, auth.ErrDriverInvitationInvalid) {
		t.Fatalf("driver invitation replay: %v", err)
	}
	activationSession, err := online.ResolveSession(ctx, activation.Token)
	if err != nil || activationSession.SessionPolicy != auth.DriverActivationSession || activationSession.UserAccountID != driver.account {
		t.Fatalf("activation identity or policy: %v", err)
	}
	if err := web.ApproveDeviceEnrollmentRequest(ctx, supervisorLogin.Token, activation.Request.ID, "synthetic first administrator flow"); err != nil {
		t.Fatalf("driver enrollment approval: %v", err)
	}
	register(driver, activation.Token, activationSession, &activation.Request.ID)
	mobile, err := auth.NewDriverMobileService(repository, web.Engine)
	if err != nil {
		t.Fatal(err)
	}
	beginDriverLogin := func() (uuid.UUID, []byte, []byte) {
		t.Helper()
		challengeID, options, err := mobile.BeginLogin(ctx, driver.identifier, installationID)
		if err != nil {
			t.Fatalf("begin driver login: %v", err)
		}
		challenge, err := repository.GetDriverLoginChallenge(ctx, challengeID)
		if err != nil {
			t.Fatal(err)
		}
		payload := firstAdminAssertion(t, options.Response.Challenge.String(), driver.credential, driver.key)
		message := append(append([]byte("tp-driver-possession\x00"), challenge.ChallengeHash...), installationID[:]...)
		digest := sha256.Sum256(message)
		r, s, err := ecdsa.Sign(rand.Reader, installationKey, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		proof := make([]byte, 64)
		r.FillBytes(proof[:32])
		s.FillBytes(proof[32:])
		return challengeID, payload, proof
	}
	finishDriverLogin := func(challenge uuid.UUID, payload, proof []byte) (auth.LoginResult, error) {
		return mobile.FinishLogin(ctx, challenge, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload)), proof, "synthetic driver", "192.0.2.10:5432")
	}
	challengeID, payload, proof := beginDriverLogin()
	driverLogin, err := finishDriverLogin(challengeID, payload, proof)
	if err != nil {
		t.Fatalf("driver passkey login: %v", err)
	}
	driverSession, err := online.ResolveSession(ctx, driverLogin.Token)
	if err != nil || driverSession.UserAccountID != driver.account || driverSession.SessionPolicy != auth.DriverSession {
		t.Fatalf("driver session identity or policy: %v", err)
	}
	var authorization uuid.UUID
	if err := db.QueryRowContext(ctx, `SELECT device_authorization_id FROM platform.auth_session WHERE id=$1`, driverSession.ID).Scan(&authorization); err != nil {
		t.Fatal(err)
	}
	// Freeze valid proofs before revocation to exercise the final issuance boundary,
	// not merely the options endpoint's filtering of revoked authorizations.
	challengeID, payload, proof = beginDriverLogin()
	if err := web.RevokeDeviceAuthorization(ctx, supervisorLogin.Token, authorization, "synthetic revocation"); err != nil {
		t.Fatalf("driver device revocation: %v", err)
	}
	if _, err := online.ResolveSession(ctx, driverLogin.Token); err == nil {
		t.Fatal("driver session survived device revocation")
	}
	if _, err := finishDriverLogin(challengeID, payload, proof); err == nil {
		t.Fatal("revoked device issued a new session from pending valid proofs")
	}
	if _, _, err := mobile.BeginLogin(ctx, driver.identifier, installationID); err == nil {
		t.Fatal("revoked device remained eligible for login")
	}

	var audit, denials int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.security_audit_event
		WHERE event_type='FIRST_COMPANY_ADMIN_CONFIRMED' AND outcome='SUCCESS' AND company_id=$1
		  AND subject_user_account_id=$2 AND actor_user_account_id=$3 AND details->>'review_login'=$4`,
		company, candidate.account, platformAdmin.account, reviewerName).Scan(&audit); err != nil || audit != 1 {
		t.Fatalf("independent approval audit count=%d err=%v", audit, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.security_audit_event
		WHERE event_type='FIRST_COMPANY_ADMIN_CONFIRMED' AND outcome='DENIED' AND details->>'review_login'=$1`, reviewerName).Scan(&denials); err != nil || denials != 6 {
		t.Fatalf("review denial audit count=%d err=%v", denials, err)
	}
	exec(`UPDATE platform.role_assignment SET lifecycle_status='REVOKED',revoked_at=now() WHERE id=$1`, assignment)
	if _, err := service.ProposeFirstCompanyAdmin(ctx, proposer, company, candidate.account); !errors.Is(err, ErrForbidden) {
		t.Fatalf("revoking the administrator reopened the initial provisioning: %v", err)
	}
	exec("ALTER ROLE " + reviewerName + " VALID UNTIL '2000-01-01 00:00:00+00'")
	if _, err := confirm(requestID, company, candidate.account); err == nil {
		t.Fatal("expired reviewer could still use an open connection")
	}
	for _, existing := range existingDrivers {
		if after := driverSnapshot(existing.person); after != beforeDrivers[existing.person] {
			t.Fatalf("existing driver %s changed during recovery and delegation", existing.person)
		}
	}
}

// firstAdminRegistration follows the existing PostgreSQL test authenticator's
// none-attestation format; the registered P-256 key signs subsequent assertions.
func firstAdminRegistration(t *testing.T, challenge string, credential []byte, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	publicKey, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1,
		-2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})
	if err != nil {
		t.Fatal(err)
	}
	clientData, err := json.Marshal(map[string]string{"type": "webauthn.create", "challenge": challenge, "origin": "http://localhost:8080"})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte("localhost"))
	data := append(rpHash[:], 0x45, 0, 0, 0, 0)
	data = append(data, make([]byte, 16)...)
	data = binary.BigEndian.AppendUint16(data, uint16(len(credential)))
	data = append(data, credential...)
	data = append(data, publicKey...)
	attestation, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "authData": data, "attStmt": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	payload, err := json.Marshal(map[string]any{"id": encode(credential), "rawId": encode(credential), "type": "public-key",
		"response": map[string]string{"clientDataJSON": encode(clientData), "attestationObject": encode(attestation)}})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func firstAdminAssertion(t *testing.T, challenge string, credential []byte, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	clientData, err := json.Marshal(map[string]string{
		"type": "webauthn.get", "challenge": challenge, "origin": "http://localhost:8080",
	})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte("localhost"))
	authenticatorData := append(rpHash[:], 0x05, 0, 0, 0, 1)
	clientHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(authenticatorData, clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	payload, err := json.Marshal(map[string]any{
		"id": encode(credential), "rawId": encode(credential), "type": "public-key",
		"response": map[string]string{"clientDataJSON": encode(clientData), "authenticatorData": encode(authenticatorData), "signature": encode(signature)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}
