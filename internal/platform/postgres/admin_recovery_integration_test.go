package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"transportation-platform/internal/application/auth"
	"transportation-platform/internal/platform/migrations"
	"transportation-platform/internal/platform/tenancy"
	"transportation-platform/internal/platform/testdb"
)

func TestAdminRecoveryPostgres16(t *testing.T) {
	if testing.Short() {
		t.Skip("requires an isolated PostgreSQL 16 container")
	}
	ctx := context.Background()
	h, err := testdb.Start(ctx, filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	migrator, err := migrations.Open(ctx, h.MigratorDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close()
	if err := migrations.Up(ctx, migrator, filepath.Join("..", "..", "..", "db", "migrations")); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", h.AdminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	person, account := uuid.New(), uuid.New()
	exec(`INSERT INTO platform.person(id,legal_name) VALUES($1,'Synthetic recovery holder')`, person)
	exec(`INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, account, person)
	exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type) VALUES($1,$2,'GLOBAL_ADMIN','PLATFORM')`, uuid.New(), person)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	ownerName, reviewerName := "tp_recovery_owner_"+suffix, "tp_recovery_review_"+suffix
	recoveryName, candidateName := "tp_recovery_app_"+suffix, "tp_candidate_app_"+suffix
	for _, role := range []string{ownerName, reviewerName, recoveryName, candidateName} {
		exec(fmt.Sprintf(`CREATE ROLE %s LOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION VALID UNTIL '%s'`, role, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
		exec(fmt.Sprintf(`GRANT USAGE ON SCHEMA platform TO %s`, role))
	}
	exec(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer) TO %s`, ownerName))
	exec(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text) TO %s`, reviewerName))
	exec(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) TO %s`, recoveryName))
	exec(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer),platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) TO %s`, candidateName))
	var authCanConsume bool
	if err := db.QueryRowContext(ctx, `SELECT has_function_privilege('tp_auth_runtime','platform.consume_admin_recovery(bytea,text,jsonb,uuid)','EXECUTE')`).Scan(&authCanConsume); err != nil || authCanConsume {
		t.Fatalf("consume must remain closed until the session gate exists: allowed=%v err=%v", authCanConsume, err)
	}
	// This grant is confined to the verified disposable harness. Migration 27
	// deliberately does not enable the unfinished recovery flow in deployment.
	exec(`GRANT EXECUTE ON FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) TO tp_auth_runtime`)
	open := func(dsn, username string) *pgxpool.Pool {
		t.Helper()
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.User = username
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	owner, reviewer := open(h.AdminDSN, ownerName), open(h.AdminDSN, reviewerName)
	authPool := open(h.AuthDSN, "tp_auth_runtime")
	recoveryPool := open(h.AdminDSN, recoveryName)
	candidatePool := open(h.AdminDSN, candidateName)
	// An accidental grant must not make the ordinary authentication role a
	// recovery operator, even when the function receives invalid input.
	if _, err := authPool.Exec(ctx, `SELECT * FROM platform.consume_admin_recovery(NULL,NULL,NULL,NULL)`); err == nil {
		t.Fatal("ordinary authentication role crossed the recovery boundary")
	}
	exec(`REVOKE EXECUTE ON FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) FROM tp_auth_runtime`)
	exec(`GRANT EXECUTE ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer) TO tp_runtime`)
	exec(`GRANT EXECUTE ON FUNCTION platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) TO tp_auth_runtime`)
	ordinaryRuntime := open(h.RuntimeDSN, "tp_runtime")
	if _, err := ordinaryRuntime.Exec(ctx, `SELECT platform.propose_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`); err == nil {
		t.Fatal("ordinary runtime crossed candidate boundary")
	}
	if _, err := authPool.Exec(ctx, `SELECT * FROM platform.consume_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL)`); err == nil {
		t.Fatal("ordinary auth crossed candidate boundary")
	}
	exec(`REVOKE EXECUTE ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer) FROM tp_runtime`)
	exec(`REVOKE EXECUTE ON FUNCTION platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) FROM tp_auth_runtime`)
	// The server clock must close a previously authenticated connection without ALTER ROLE or REVOKE.
	timed, err := candidatePool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec(fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '%s'`, candidateName, time.Now().UTC().Add(2*time.Second).Format(time.RFC3339Nano)))
	if _, err := timed.Exec(ctx, `SELECT * FROM platform.consume_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2200 * time.Millisecond)
	if _, err := timed.Exec(ctx, `SELECT * FROM platform.consume_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL)`); err == nil {
		t.Fatal("clock-expired open candidate connection accepted")
	}
	exec(fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '%s'`, candidateName, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
	timed.Release()
	// SQL must reject even an explicitly granted role with unsafe attributes.
	roleConn, err := recoveryPool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec(`CREATE ROLE tp_recovery_test_group NOLOGIN`)
	for _, tc := range []struct{ set, reset string }{
		{fmt.Sprintf(`ALTER ROLE %s INHERIT`, recoveryName), fmt.Sprintf(`ALTER ROLE %s NOINHERIT`, recoveryName)},
		{fmt.Sprintf(`ALTER ROLE %s NOLOGIN`, recoveryName), fmt.Sprintf(`ALTER ROLE %s LOGIN`, recoveryName)},
		{fmt.Sprintf(`ALTER ROLE %s VALID UNTIL 'infinity'`, recoveryName), fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '%s'`, recoveryName, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339))},
		{fmt.Sprintf(`GRANT tp_recovery_test_group TO %s`, recoveryName), fmt.Sprintf(`REVOKE tp_recovery_test_group FROM %s`, recoveryName)},
	} {
		exec(tc.set)
		if _, err := roleConn.Exec(ctx, `SELECT * FROM platform.consume_admin_recovery(NULL,NULL,NULL,NULL)`); err == nil {
			t.Fatalf("unsafe role attributes accepted: %s", tc.set)
		}
		exec(tc.reset)
	}
	roleConn.Release()
	// Keep real connections open while their login validity expires.
	for _, tc := range []struct {
		name  string
		pool  *pgxpool.Pool
		query string
	}{
		{recoveryName, recoveryPool, `SELECT * FROM platform.consume_admin_recovery(NULL,NULL,NULL,NULL)`},
		{candidateName, candidatePool, `SELECT platform.propose_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`},
		{candidateName, candidatePool, `SELECT * FROM platform.consume_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL)`},
	} {
		conn, err := tc.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, tc.query); err != nil {
			t.Fatalf("valid temporary login: %v", err)
		}
		exec(fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '2000-01-01 UTC'`, tc.name))
		if _, err := conn.Exec(ctx, tc.query); err == nil {
			t.Fatalf("expired open connection accepted for %s", tc.name)
		}
		exec(fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '%s'`, tc.name, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
		conn.Release()
	}
	if _, err := owner.Exec(ctx, `SELECT * FROM platform.admin_credential_recovery`); err == nil {
		t.Fatal("owner can read recovery ledger directly")
	}
	if _, err := reviewer.Exec(ctx, `SELECT * FROM platform.admin_credential_recovery`); err == nil {
		t.Fatal("reviewer can read recovery ledger directly")
	}
	if _, err := authPool.Exec(ctx, `SELECT * FROM platform.admin_credential_recovery`); err == nil {
		t.Fatal("authentication runtime can read recovery ledger directly")
	}
	// Even an erroneous cross-grant cannot turn either login into the other
	// human boundary; each function checks session_user and role properties.
	exec(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text) TO %s`, ownerName))
	exec(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer) TO %s`, reviewerName))
	if _, err := owner.Exec(ctx, `SELECT platform.confirm_admin_recovery($1,$2,$3,$4)`, uuid.New(), person, account, "CASE"); err == nil {
		t.Fatal("platform owner could act as reviewer")
	}
	if _, err := reviewer.Exec(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,$4,$5,$6,$7)`, uuid.New(), person, account, "x@example.test", auth.HashSessionToken(bytes.Repeat([]byte{0x71}, 32)), "CASE", 300); err == nil {
		t.Fatal("reviewer could act as platform owner")
	}
	token := bytes.Repeat([]byte{0x51}, 32)
	var mismatch *uuid.UUID
	if err := owner.QueryRow(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,$4,$5,$6,$7)`, uuid.New(), uuid.New(), account, "holder@example.test", auth.HashSessionToken(token), "CASE-2026-001", 300).Scan(&mismatch); err != nil || mismatch != nil {
		t.Fatalf("mismatched person proposed=%v err=%v", mismatch, err)
	}
	request := uuid.New()
	var proposed *uuid.UUID
	if err := owner.QueryRow(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,$4,$5,$6,$7)`, request, person, account, "holder@example.test", auth.HashSessionToken(token), "CASE-2026-001", 300).Scan(&proposed); err != nil || proposed == nil || *proposed != request {
		t.Fatalf("propose = %v, %v", proposed, err)
	}
	var approved bool
	if err := reviewer.QueryRow(ctx, `SELECT platform.confirm_admin_recovery($1,$2,$3,$4)`, request, person, account, "WRONG-REFERENCE").Scan(&approved); err != nil || approved {
		t.Fatalf("mismatched reference approved=%v err=%v", approved, err)
	}
	if err := reviewer.QueryRow(ctx, `SELECT platform.confirm_admin_recovery($1,$2,$3,$4)`, request, person, account, "CASE-2026-001").Scan(&approved); err != nil || !approved {
		t.Fatalf("approve = %v, %v", approved, err)
	}
	hash, parameters, err := auth.HashPassword("holder selected a unique password")
	if err != nil {
		t.Fatal(err)
	}
	const consume = `SELECT user_account_id,person_id FROM platform.consume_admin_recovery($1,$2,$3,$4)`
	// A concurrent uncommitted unique identifier is invisible to the eligibility
	// query but blocks the later INSERT. Release it only after the database clock expires.
	conflictPerson, conflictAccount := uuid.New(), uuid.New()
	exec(`INSERT INTO platform.person(id,legal_name) VALUES($1,'Conflict fixture')`, conflictPerson)
	exec(`INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, conflictAccount, conflictPerson)
	blockedIdentifier := func(identifier, role string, expiry time.Time, consume func() error) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform.login_identifier(id,user_account_id,normalized_identifier) VALUES($1,$2,$3)`, uuid.New(), conflictAccount, identifier); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- consume() }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var waiting bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE usename=$1 AND wait_event_type='Lock' AND wait_event='transactionid')`, role).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("consume did not block on the uncommitted identifier")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := db.ExecContext(ctx, `SELECT pg_sleep(greatest(0,extract(epoch FROM ($1::timestamptz-clock_timestamp()))+0.1))`, expiry); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		return <-result
	}
	var recoveryExpiry time.Time
	if err := db.QueryRowContext(ctx, `UPDATE platform.admin_credential_recovery SET expires_at=clock_timestamp()+interval '4 seconds' WHERE id=$1 RETURNING expires_at`, request).Scan(&recoveryExpiry); err != nil {
		t.Fatal(err)
	}
	err = blockedIdentifier("holder@example.test", recoveryName, recoveryExpiry, func() error {
		var a, p uuid.UUID
		return recoveryPool.QueryRow(ctx, consume, auth.HashSessionToken(token), hash, json.RawMessage(parameters), uuid.New()).Scan(&a, &p)
	})
	if err == nil {
		t.Fatal("recovery consumed after identifier lock and expiry")
	}
	var recoveryWrites int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM platform.login_identifier WHERE user_account_id=$1)+(SELECT count(*) FROM platform.password_credential WHERE user_account_id=$1)+(SELECT count(*) FROM platform.admin_credential_recovery WHERE id=$2 AND (status<>'APPROVED' OR consumed_at IS NOT NULL))`, account, request).Scan(&recoveryWrites); err != nil || recoveryWrites != 0 {
		t.Fatalf("expired recovery left writes=%d err=%v", recoveryWrites, err)
	}
	exec(`UPDATE platform.admin_credential_recovery SET expires_at=clock_timestamp()+interval '5 minutes' WHERE id=$1`, request)
	// Expiry while the call is blocked on the account lock must prevent writes.
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text,27001))`, account); err != nil {
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		var a, p uuid.UUID
		blocked <- recoveryPool.QueryRow(ctx, consume, auth.HashSessionToken(token), hash, json.RawMessage(parameters), uuid.New()).Scan(&a, &p)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE usename=$1 AND wait_event='advisory')`, recoveryName).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recovery call did not block on advisory lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	exec(fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '2000-01-01 UTC'`, recoveryName))
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-blocked; err == nil {
		t.Fatal("expired blocked recovery succeeded")
	}
	var premature int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.password_credential WHERE user_account_id=$1`, account).Scan(&premature); err != nil || premature != 0 {
		t.Fatalf("expired blocked recovery wrote credentials: count=%d err=%v", premature, err)
	}
	exec(fmt.Sprintf(`ALTER ROLE %s VALID UNTIL '%s'`, recoveryName, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var gotAccount, gotPerson uuid.UUID
			err := recoveryPool.QueryRow(ctx, consume, auth.HashSessionToken(token), hash, json.RawMessage(parameters), uuid.New()).Scan(&gotAccount, &gotPerson)
			results <- err == nil && gotAccount == account && gotPerson == person
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for success := range results {
		if success {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent consumption winners = %d, want 1", winners)
	}
	var credentials, roles int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM platform.password_credential WHERE user_account_id=$1 AND purpose='LOGIN' AND status='ACTIVE'), (SELECT count(*) FROM platform.role_assignment WHERE person_id=$2 AND role_code='GLOBAL_ADMIN' AND lifecycle_status='ACTIVE')`, account, person).Scan(&credentials, &roles); err != nil || credentials != 1 || roles != 1 {
		t.Fatalf("credentials=%d roles=%d err=%v", credentials, roles, err)
	}
	runtimePool := open(h.RuntimeDSN, "tp_runtime")
	driverPool := open(h.DriverAuthDSN, "tp_driver_auth_runtime")
	repository, err := NewOnlineAuthRepository(runtimePool, authPool, driverPool)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SetRecoveryPools(recoveryPool, candidatePool); err != nil {
		t.Fatal(err)
	}
	online, err := auth.NewOnlineAuthService(repository)
	if err != nil {
		t.Fatal(err)
	}
	login, err := online.Login(ctx, "holder@example.test", "holder selected a unique password", "192.0.2.20:443", "synthetic recovery")
	if err != nil {
		t.Fatalf("recovered login: %v", err)
	}
	var allowed bool
	if allowed, err = online.RecoverySessionAllowed(ctx, login.Token); err != nil || allowed {
		t.Fatalf("password-only recovery session allowed=%v err=%v", allowed, err)
	}
	company := uuid.New()
	exec(`INSERT INTO platform.company(id,slug,legal_name) VALUES($1,$2,'Synthetic tenant')`, company, "recovery-"+suffix)
	exec(`INSERT INTO platform.company_membership(id,company_id,person_id,status) VALUES($1,$2,$3,'ACTIVE')`, uuid.New(), company, person)
	exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type,company_id) VALUES($1,$2,'COMPANY_ADMIN','COMPANY',$3)`, uuid.New(), person, company)
	principal := Principal{UserAccountID: account, PersonID: person, Active: true, SessionID: login.Session.ID, SessionTokenHash: auth.HashSessionToken(login.Token)}
	requestAuth := AuthorizationRequest{Principal: principal, ScopeType: "COMPANY", CompanyID: &company, PermissionCode: "company.update"}
	called := false
	for _, invalid := range []struct {
		name string
		id   uuid.UUID
		hash []byte
	}{
		{name: "no session", id: uuid.Nil},
		{name: "no session ID", id: uuid.Nil, hash: principal.SessionTokenHash},
		{name: "no token hash", id: principal.SessionID},
		{name: "wrong session ID", id: uuid.New(), hash: principal.SessionTokenHash},
	} {
		request := requestAuth
		request.Principal.SessionID, request.Principal.SessionTokenHash = invalid.id, invalid.hash
		called = false
		decision, err := WithAuthorizedTenantTx(ctx, runtimePool, tenancy.Tenant(company), request, func(context.Context, pgx.Tx) error { called = true; return nil })
		if err != nil || decision.Allowed || called {
			t.Fatalf("%s must fail closed: decision=%+v called=%v err=%v", invalid.name, decision, called, err)
		}
	}
	called = false
	decision, err := WithAuthorizedTenantTx(ctx, runtimePool, tenancy.Tenant(company), requestAuth, func(context.Context, pgx.Tx) error { called = true; return nil })
	if err != nil || decision.Allowed || called {
		t.Fatalf("password-only tenant mutation: decision=%+v called=%v err=%v", decision, called, err)
	}
	credential := uuid.New()
	exec(`INSERT INTO platform.authenticator_credential(id,user_account_id,credential_id,public_key) VALUES($1,$2,$3,$4)`, credential, account, bytes.Repeat([]byte{0x73}, 32), []byte{1})
	exec(`UPDATE platform.auth_session SET authentication_level='WEBAUTHN_STEP_UP',step_up_expires_at=clock_timestamp()+interval '5 minutes',step_up_credential_id=$1 WHERE id=$2`, credential, login.Session.ID)
	if allowed, err = online.RecoverySessionAllowed(ctx, login.Token); err != nil || !allowed {
		t.Fatalf("stepped-up recovery session allowed=%v err=%v", allowed, err)
	}
	called = false
	decision, err = WithAuthorizedTenantTx(ctx, runtimePool, tenancy.Tenant(company), requestAuth, func(context.Context, pgx.Tx) error { called = true; return nil })
	if err != nil || !decision.Allowed || !called {
		t.Fatalf("stepped-up tenant authorization: decision=%+v called=%v err=%v", decision, called, err)
	}
	// The candidate must be a new identity and company member with no role.
	// Temporary test grants are never included in the migration.

	candidates, err := auth.NewCompanyCandidateService(repository)
	if err != nil {
		t.Fatal(err)
	}
	session, err := online.ResolveSession(ctx, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := candidates.Issue(ctx, login.Token, session, company, "candidate@example.test", "Synthetic Candidate", 300)
	if err != nil {
		t.Fatalf("candidate proposal: %v", err)
	}
	for _, scenario := range []string{"invitation", "step-up"} {
		identifier := "blocked-" + scenario + "@example.test"
		if scenario == "step-up" {
			exec(`UPDATE platform.auth_session SET step_up_expires_at=clock_timestamp()+interval '5 seconds' WHERE id=$1`, login.Session.ID)
		}
		blockedInvitation, err := candidates.Issue(ctx, login.Token, session, company, identifier, "Blocked Candidate", 300)
		if err != nil {
			t.Fatalf("%s proposal: %v", scenario, err)
		}
		var expiry time.Time
		if scenario == "invitation" {
			if err := db.QueryRowContext(ctx, `UPDATE platform.company_candidate_invitation SET expires_at=clock_timestamp()+interval '4 seconds' WHERE id=$1 RETURNING expires_at`, blockedInvitation.ID).Scan(&expiry); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := db.QueryRowContext(ctx, `SELECT step_up_expires_at FROM platform.auth_session WHERE id=$1`, login.Session.ID).Scan(&expiry); err != nil {
				t.Fatal(err)
			}
			exec(`UPDATE platform.company_candidate_invitation SET expires_at=clock_timestamp()+interval '5 minutes' WHERE id=$1`, blockedInvitation.ID)
		}
		newPerson, newAccount, newCredential := uuid.New(), uuid.New(), uuid.New()
		err = blockedIdentifier(identifier, candidateName, expiry, func() error {
			var a, p uuid.UUID
			return candidatePool.QueryRow(ctx, `SELECT * FROM platform.consume_company_candidate($1,$2,$3,$4,$5,$6)`, auth.HashSessionToken(blockedInvitation.Token), hash, json.RawMessage(parameters), newPerson, newAccount, newCredential).Scan(&a, &p)
		})
		if err == nil {
			t.Fatalf("candidate consumed after %s expired during identifier lock", scenario)
		}
		var writes int
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM platform.person WHERE id=$1)+(SELECT count(*) FROM platform.user_account WHERE id=$2)+(SELECT count(*) FROM platform.login_identifier WHERE normalized_identifier=$3)+(SELECT count(*) FROM platform.password_credential WHERE id=$4)+(SELECT count(*) FROM platform.company_membership WHERE person_id=$1)+(SELECT count(*) FROM platform.company_candidate_invitation WHERE id=$5 AND (consumed_at IS NOT NULL OR candidate_account_id IS NOT NULL))`, newPerson, newAccount, identifier, newCredential, blockedInvitation.ID).Scan(&writes); err != nil || writes != 0 {
			t.Fatalf("%s left writes=%d err=%v", scenario, writes, err)
		}
		if scenario == "step-up" {
			exec(`UPDATE platform.auth_session SET step_up_expires_at=clock_timestamp()+interval '5 minutes' WHERE id=$1`, login.Session.ID)
		}
	}
	type candidateResult struct {
		account, person uuid.UUID
		err             error
	}
	consumed := make(chan candidateResult, 2)
	for i := 0; i < 2; i++ {
		go func() {
			gotAccount, gotPerson, err := candidates.Consume(ctx, issued.Token, "candidate chooses a separate password")
			consumed <- candidateResult{account: gotAccount, person: gotPerson, err: err}
		}()
	}
	var candidateAccount, candidatePerson uuid.UUID
	candidateWinners := 0
	for i := 0; i < 2; i++ {
		result := <-consumed
		if result.err == nil {
			candidateWinners++
			candidateAccount, candidatePerson = result.account, result.person
		}
	}
	if candidateWinners != 1 || candidateAccount == uuid.Nil || candidatePerson == uuid.Nil || candidateAccount == account || candidatePerson == person {
		t.Fatalf("candidate concurrent consumption: winners=%d account=%v person=%v", candidateWinners, candidateAccount, candidatePerson)
	}
	var membershipCount, roleCount int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM platform.company_membership WHERE company_id=$1 AND person_id=$2 AND status='ACTIVE'), (SELECT count(*) FROM platform.role_assignment WHERE person_id=$2)`, company, candidatePerson).Scan(&membershipCount, &roleCount); err != nil || membershipCount != 1 || roleCount != 0 {
		t.Fatalf("candidate membership=%d roles=%d err=%v", membershipCount, roleCount, err)
	}
	if _, _, err := candidates.Consume(ctx, issued.Token, "candidate chooses a separate password"); err == nil {
		t.Fatal("candidate token replay succeeded")
	}
	expiredCandidate, err := candidates.Issue(ctx, login.Token, session, company, "expired-candidate@example.test", "Expired Candidate", 300)
	if err != nil {
		t.Fatalf("expired candidate proposal: %v", err)
	}
	exec(`UPDATE platform.company_candidate_invitation SET created_at=clock_timestamp()-interval '2 minutes', expires_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, expiredCandidate.ID)
	if _, _, err := candidates.Consume(ctx, expiredCandidate.Token, "candidate chooses a separate password"); err == nil {
		t.Fatal("expired candidate invitation was consumed")
	}
	var expiredIdentityCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.login_identifier WHERE normalized_identifier='expired-candidate@example.test'`).Scan(&expiredIdentityCount); err != nil || expiredIdentityCount != 0 {
		t.Fatalf("expired candidate created identity: count=%d err=%v", expiredIdentityCount, err)
	}
	exec(`UPDATE platform.authenticator_credential SET status='REVOKED',revoked_at=clock_timestamp() WHERE id=$1`, credential)
	if allowed, err = online.RecoverySessionAllowed(ctx, login.Token); err != nil || allowed {
		t.Fatalf("revoked credential allowed=%v err=%v", allowed, err)
	}

	// An approved authorization that expires unused must not be consumable and
	// must not permanently prevent a fresh, independently approved request.
	secondPerson, secondAccount := uuid.New(), uuid.New()
	exec(`INSERT INTO platform.person(id,legal_name) VALUES($1,'Second synthetic holder')`, secondPerson)
	exec(`INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, secondAccount, secondPerson)
	exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type) VALUES($1,$2,'GLOBAL_ADMIN','PLATFORM')`, uuid.New(), secondPerson)
	secondToken := bytes.Repeat([]byte{0x52}, 32)
	secondRequest := uuid.New()
	if err := owner.QueryRow(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,$4,$5,$6,$7)`, secondRequest, secondPerson, secondAccount, "second@example.test", auth.HashSessionToken(secondToken), "CASE-2026-002", 300).Scan(&proposed); err != nil || proposed == nil {
		t.Fatalf("second proposal = %v, %v", proposed, err)
	}
	if err := reviewer.QueryRow(ctx, `SELECT platform.confirm_admin_recovery($1,$2,$3,$4)`, secondRequest, secondPerson, secondAccount, "CASE-2026-002").Scan(&approved); err != nil || !approved {
		t.Fatalf("second approval = %v, %v", approved, err)
	}
	exec(`UPDATE platform.admin_credential_recovery SET created_at=clock_timestamp()-interval '2 minutes', expires_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, secondRequest)
	var consumedAccount, consumedPerson uuid.UUID
	if err := recoveryPool.QueryRow(ctx, consume, auth.HashSessionToken(secondToken), hash, json.RawMessage(parameters), uuid.New()).Scan(&consumedAccount, &consumedPerson); err == nil {
		t.Fatal("expired authorization was consumed")
	}
	newRequest := uuid.New()
	if err := owner.QueryRow(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,$4,$5,$6,$7)`, newRequest, secondPerson, secondAccount, "second@example.test", auth.HashSessionToken(bytes.Repeat([]byte{0x53}, 32)), "CASE-2026-003", 300).Scan(&proposed); err != nil || proposed == nil || *proposed != newRequest {
		t.Fatalf("replacement after expiry = %v, %v", proposed, err)
	}
}
