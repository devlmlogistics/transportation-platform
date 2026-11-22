package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"transportation-platform/internal/platform/migrations"
	"transportation-platform/internal/platform/testdb"
)

func TestTemporaryRoleLifetimePostgres16(t *testing.T) {
	if testing.Short() {
		t.Skip("requires isolated PostgreSQL 16")
	}
	ctx := context.Background()
	root := filepath.Join("..", "..", "..")
	h, err := testdb.Start(ctx, root)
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
	dir := filepath.Join(root, "db", "migrations")
	if err := migrations.Up(ctx, migrator, dir); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", h.AdminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Capture the published implementations and prove Down restores them exactly.
	if err := migrations.DownTo(ctx, migrator, dir, 28); err != nil {
		t.Fatal(err)
	}
	definitions := func() string {
		t.Helper()
		var s string
		if err := db.QueryRowContext(ctx, `SELECT pg_get_functiondef('platform.admin_recovery_operator(text)'::regprocedure) || pg_get_functiondef('platform.confirm_first_company_admin(uuid,uuid,uuid)'::regprocedure)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	original := definitions()
	marker := uuid.New()
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.security_audit_event(id,event_type,outcome,details) VALUES($1,'SYNTHETIC_BEFORE_29','SUCCESS','{"marker":true}'::jsonb)`, marker); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(ctx, migrator, dir); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform.security_audit_event WHERE id=$1 AND event_type='SYNTHETIC_BEFORE_29' AND details='{"marker":true}'::jsonb)`, marker).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("28-to-29 preservation=%v err=%v", preserved, err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	roles := []struct{ name, fn, query string }{
		{"tp_recovery_owner_" + suffix, "platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer)", "SELECT platform.propose_admin_recovery(NULL,NULL,NULL,NULL,NULL,NULL,NULL)"},
		{"tp_recovery_review_" + suffix, "platform.confirm_admin_recovery(uuid,uuid,uuid,text)", "SELECT platform.confirm_admin_recovery(NULL,NULL,NULL,NULL)"},
		{"tp_recovery_app_" + suffix, "platform.consume_admin_recovery(bytea,text,jsonb,uuid)", "SELECT * FROM platform.consume_admin_recovery(NULL,NULL,NULL,NULL)"},
		{"tp_candidate_app_" + suffix, "platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer)", "SELECT platform.propose_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)"},
		{"tp_candidate_app_" + suffix, "platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid)", "SELECT * FROM platform.consume_company_candidate(NULL,NULL,NULL,NULL,NULL,NULL)"},
		{"tp_first_admin_review_" + suffix, "platform.confirm_first_company_admin(uuid,uuid,uuid)", "SELECT platform.confirm_first_company_admin(NULL,NULL,NULL)"},
	}
	pools := map[string]*pgxpool.Pool{}
	for _, r := range roles {
		if pools[r.name] == nil {
			exec(fmt.Sprintf("CREATE ROLE %s LOGIN NOINHERIT VALID UNTIL '%s'", r.name, time.Now().UTC().Add(3*time.Hour+59*time.Minute).Format(time.RFC3339)))
			exec("GRANT USAGE ON SCHEMA platform TO " + r.name)
			cfg, e := pgxpool.ParseConfig(h.AdminDSN)
			if e != nil {
				t.Fatal(e)
			}
			cfg.ConnConfig.User = r.name
			p, e := pgxpool.NewWithConfig(ctx, cfg)
			if e != nil {
				t.Fatal(e)
			}
			pools[r.name] = p
			defer p.Close()
		}
		exec("GRANT EXECUTE ON FUNCTION " + r.fn + " TO " + r.name)
	}
	check := func(want bool) {
		t.Helper()
		for _, r := range roles {
			_, e := pools[r.name].Exec(ctx, r.query)
			if (e == nil) != want {
				t.Errorf("%s accepted=%v want=%v error=%v", r.name, e == nil, want, e)
			}
		}
	}
	check(false)
	// A failing audit write must roll back the policy update atomically.
	exec(`CREATE FUNCTION platform.test_reject_policy_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.event_type='TEMPORARY_ROLE_LIFETIME_POLICY_CHANGED' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_reject_policy_audit BEFORE INSERT ON platform.security_audit_event FOR EACH ROW EXECUTE FUNCTION platform.test_reject_policy_audit()`)
	if _, err := db.ExecContext(ctx, `UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'`); err == nil {
		t.Fatal("policy change succeeded despite audit failure")
	}
	var unchanged bool
	if err := db.QueryRowContext(ctx, `SELECT mode='PRODUCTION' FROM platform.temporary_role_lifetime_policy WHERE policy_key='default'`).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("policy changed despite audit failure: %v %v", unchanged, err)
	}
	exec(`DROP TRIGGER test_reject_policy_audit ON platform.security_audit_event`)
	exec(`DROP FUNCTION platform.test_reject_policy_audit()`)
	for name := range pools {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", name, time.Now().UTC().Add(29*time.Minute).Format(time.RFC3339)))
	}
	check(true)
	for name := range pools {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", name, time.Now().UTC().Add(3*time.Hour+59*time.Minute).Format(time.RFC3339)))
	}
	// Invalid values cannot be installed, and session variables cannot relax it.
	if _, err := db.ExecContext(ctx, "UPDATE platform.temporary_role_lifetime_policy SET mode='INVALID'"); err == nil {
		t.Error("invalid policy accepted")
	}
	if _, err := db.ExecContext(ctx, "TRUNCATE platform.temporary_role_lifetime_policy"); err == nil {
		t.Error("policy truncation accepted")
	}
	for _, p := range pools {
		if _, err := p.Exec(ctx, "SET app.temporary_role_lifetime = '4 hours'"); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	exec("UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'")
	check(true)
	t.Run("policy_change_waits_for_authorized_transaction", func(t *testing.T) {
		operation, err := pools[roles[0].name].Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer operation.Rollback(ctx)
		if _, err := operation.Exec(ctx, roles[0].query); err != nil {
			t.Fatal(err)
		}
		writer, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback()
		if _, err := writer.ExecContext(ctx, "SET LOCAL lock_timeout='300ms'"); err != nil {
			t.Fatal(err)
		}
		_, err = writer.ExecContext(ctx, "UPDATE platform.temporary_role_lifetime_policy SET mode='PRODUCTION' WHERE policy_key='default'")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("policy changed before authorized transaction completed: %v", err)
		}
		if err := operation.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
	// The trusted writer must wait for the authorized operation, even while it
	// waits on an unrelated business lock. Observe the actual PostgreSQL blocker.
	startTightening := func(readerPID int) <-chan error {
		t.Helper()
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var writerPID int
		if err := conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&writerPID); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() {
			defer conn.Close()
			_, err := conn.ExecContext(ctx, "UPDATE platform.temporary_role_lifetime_policy SET mode='PRODUCTION' WHERE policy_key='default'")
			result <- err
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var waiting bool
			if err := db.QueryRowContext(ctx, "SELECT $1=ANY(pg_blocking_pids($2))", readerPID, writerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				return result
			}
			select {
			case err := <-result:
				t.Fatalf("policy writer completed before reader: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("policy writer did not wait for authorized reader")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	policyReview := "tp_first_admin_review_" + suffix
	policyBlocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer policyBlocker.Rollback()
	if _, err := policyBlocker.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text,26027))`, policyReview); err != nil {
		t.Fatal(err)
	}
	policyConn, err := pools[policyReview].Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer policyConn.Release()
	var policyBlockerPID, policyReviewPID int
	if err := policyBlocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&policyBlockerPID); err != nil {
		t.Fatal(err)
	}
	if err := policyConn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&policyReviewPID); err != nil {
		t.Fatal(err)
	}
	policyResult := make(chan error, 1)
	go func() {
		_, err := policyConn.Exec(ctx, `SELECT platform.confirm_first_company_admin($1,$2,$3)`, uuid.New(), uuid.New(), uuid.New())
		policyResult <- err
	}()
	deadlinePolicy := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT $1=ANY(pg_blocking_pids($2))`, policyBlockerPID, policyReviewPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadlinePolicy) {
			t.Fatal("reviewer never reached policy-change lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	policyWrite := startTightening(policyReviewPID)
	if err := policyBlocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-policyResult; err != nil {
		t.Fatalf("review failed before policy change: %v", err)
	}
	if err := <-policyWrite; err != nil {
		t.Fatalf("policy change failed: %v", err)
	}
	if _, err := policyConn.Exec(ctx, roles[len(roles)-1].query); err == nil {
		t.Error("reviewer accepted after policy change committed")
	}
	policyConn.Release()
	exec("UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'")
	t.Run("reader_waits_for_policy_writer_then_sees_production", func(t *testing.T) {
		writer, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback()
		if _, err := writer.ExecContext(ctx, "UPDATE platform.temporary_role_lifetime_policy SET mode='PRODUCTION' WHERE policy_key='default'"); err != nil {
			t.Fatal(err)
		}
		var writerPID, readerPID int
		if err := writer.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&writerPID); err != nil {
			t.Fatal(err)
		}
		reader, err := pools[roles[0].name].Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Release()
		if err := reader.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&readerPID); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { _, err := reader.Exec(ctx, roles[0].query); result <- err }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var waiting bool
			if err := db.QueryRowContext(ctx, "SELECT $1=ANY(pg_blocking_pids($2))", writerPID, readerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			select {
			case err := <-result:
				t.Fatalf("reader did not wait for policy writer: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("reader did not reach policy lock")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err := writer.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err == nil {
			t.Fatal("reader accepted stale DEMO after policy writer committed")
		}
	})
	exec("UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'")
	// Snapshot-isolated transactions must fail closed even if they captured DEMO
	// before a trusted administrator tightened the policy. Exercise each public
	// temporary-role boundary under both PostgreSQL snapshot isolation levels.
	for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		for _, r := range roles {
			t.Run(string(isolation)+"/"+r.fn, func(t *testing.T) {
				exec("UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'")
				tx, err := pools[r.name].BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				var snapshot int
				if err := tx.QueryRow(ctx, "SELECT 1").Scan(&snapshot); err != nil {
					t.Fatal(err)
				}
				exec("UPDATE platform.temporary_role_lifetime_policy SET mode='PRODUCTION' WHERE policy_key='default'")
				_, err = tx.Exec(ctx, r.query)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "25001" {
					t.Fatalf("snapshot-isolated operation: got %v, want SQLSTATE 25001", err)
				}
			})
		}
	}
	// Missing policy still locks the table: multiple valid readers may coexist,
	// but a trusted insertion must wait until both transactions finish.
	exec("DELETE FROM platform.temporary_role_lifetime_policy WHERE policy_key='default'")
	for _, r := range roles[:2] {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", r.name, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
	}
	t.Run("missing_policy_concurrent_readers_block_insert", func(t *testing.T) {
		var readers []pgx.Tx
		for _, r := range roles[:2] {
			tx, err := pools[r.name].Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, r.query); err != nil {
				t.Fatal(err)
			}
			readers = append(readers, tx)
		}
		writer, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback()
		if _, err := writer.ExecContext(ctx, "SET LOCAL lock_timeout='300ms'"); err != nil {
			t.Fatal(err)
		}
		_, err = writer.ExecContext(ctx, "INSERT INTO platform.temporary_role_lifetime_policy(policy_key,mode) VALUES ('default','DEMO')")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("insert bypassed absent-policy readers: %v", err)
		}
		for _, tx := range readers {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	})
	exec("INSERT INTO platform.temporary_role_lifetime_policy(policy_key,mode) VALUES ('default','DEMO')")
	for _, r := range roles[:2] {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", r.name, time.Now().UTC().Add(3*time.Hour+59*time.Minute).Format(time.RFC3339)))
	}
	// Also exercise the shared recovery guard across its account advisory lock.
	person, account, recoveryRequest := uuid.New(), uuid.New(), uuid.New()
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.person(id,legal_name) VALUES($1,'Synthetic policy holder')`, person); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, account, person); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type) VALUES($1,$2,'GLOBAL_ADMIN','PLATFORM')`, uuid.New(), person); err != nil {
		t.Fatal(err)
	}
	recoveryBlocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer recoveryBlocker.Rollback()
	if _, err := recoveryBlocker.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text,27001))`, account); err != nil {
		t.Fatal(err)
	}
	recoveryConn, err := pools["tp_recovery_owner_"+suffix].Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer recoveryConn.Release()
	var recoveryBlockerPID, recoveryPID int
	if err := recoveryBlocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&recoveryBlockerPID); err != nil {
		t.Fatal(err)
	}
	if err := recoveryConn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&recoveryPID); err != nil {
		t.Fatal(err)
	}
	recoveryResult := make(chan error, 1)
	go func() {
		_, err := recoveryConn.Exec(ctx, `SELECT platform.propose_admin_recovery($1,$2,$3,'synthetic-policy@example.test',decode(repeat('aa',32),'hex'),'synthetic-case',300)`, recoveryRequest, person, account)
		recoveryResult <- err
	}()
	recoveryDeadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT $1=ANY(pg_blocking_pids($2))`, recoveryBlockerPID, recoveryPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(recoveryDeadline) {
			t.Fatal("recovery never reached policy-change lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	recoveryWrite := startTightening(recoveryPID)
	if err := recoveryBlocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-recoveryResult; err != nil {
		t.Fatalf("recovery failed before policy change: %v", err)
	}
	if err := <-recoveryWrite; err != nil {
		t.Fatalf("policy change failed: %v", err)
	}
	var persisted bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM platform.admin_credential_recovery WHERE id=$1)`, recoveryRequest).Scan(&persisted); err != nil || !persisted {
		t.Fatalf("recovery did not commit before policy tightened: %v %v", persisted, err)
	}
	if _, err := recoveryConn.Exec(ctx, roles[0].query); err == nil {
		t.Error("recovery accepted after policy change committed")
	}
	recoveryConn.Release()
	exec("UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO' WHERE policy_key='default'")
	// A reviewer that expires while waiting for its advisory lock must fail,
	// even though its connection and initial authorization were valid.
	reviewName := "tp_first_admin_review_" + suffix
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text,26027))`, reviewName); err != nil {
		t.Fatal(err)
	}
	review, err := pools[reviewName].Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer review.Release()
	var blockerPID, reviewPID int
	if err := blocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	if err := review.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&reviewPID); err != nil {
		t.Fatal(err)
	}
	exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", reviewName, time.Now().UTC().Add(5*time.Second).Format(time.RFC3339Nano)))
	result := make(chan error, 1)
	go func() {
		_, err := review.Exec(ctx, `SELECT platform.confirm_first_company_admin($1,$2,$3)`, uuid.New(), uuid.New(), uuid.New())
		result <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT $1=ANY(pg_blocking_pids($2))`, blockerPID, reviewPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reviewer never reached advisory lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := blocker.ExecContext(ctx, `SELECT pg_sleep(greatest(0,extract(epoch FROM (rolvaliduntil-clock_timestamp())))+0.1) FROM pg_roles WHERE rolname=$1`, reviewName); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil {
		t.Error("reviewer expired during lock wait was accepted")
	}
	review.Release()
	exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", reviewName, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
	for name := range pools {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", name, time.Now().UTC().Add(4*time.Hour+time.Minute).Format(time.RFC3339)))
	}
	check(false)
	for name := range pools {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", name, time.Now().UTC().Add(15*time.Minute).Format(time.RFC3339)))
	}
	check(true)
	for _, role := range []string{"tp_runtime", "tp_auth_runtime", "tp_driver_auth_runtime", "tp_bootstrap_runtime"} {
		var writable bool
		if err := db.QueryRowContext(ctx, `SELECT has_table_privilege($1, 'platform.temporary_role_lifetime_policy', 'UPDATE')`, role).Scan(&writable); err != nil || writable {
			t.Errorf("%s policy update=%v err=%v", role, writable, err)
		}
	}
	for name, p := range pools {
		if _, e := p.Exec(ctx, "UPDATE platform.temporary_role_lifetime_policy SET mode='DEMO'"); e == nil {
			t.Errorf("%s can change policy", name)
		}
		conn, e := p.Acquire(ctx)
		if e != nil {
			t.Fatal(e)
		}
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '2000-01-01 UTC'", name))
		for _, r := range roles {
			if r.name == name {
				if _, e := conn.Exec(ctx, r.query); e == nil {
					t.Errorf("expired open connection accepted for %s", name)
				}
			}
		}
		conn.Release()
	}
	var count int
	if e := db.QueryRowContext(ctx, "SELECT count(*) FROM platform.security_audit_event WHERE event_type='TEMPORARY_ROLE_LIFETIME_POLICY_CHANGED'").Scan(&count); e != nil || count != 33 {
		t.Fatalf("audit count=%d err=%v", count, e)
	}
	var audit bool
	if e := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform.security_audit_event WHERE event_type='TEMPORARY_ROLE_LIFETIME_POLICY_CHANGED' AND details->>'previous_mode'='PRODUCTION' AND details->>'new_mode'='DEMO' AND details->>'operation'='UPDATE' AND details->>'operator'='postgres')`).Scan(&audit); e != nil || !audit {
		t.Fatalf("policy audit details=%v err=%v", audit, e)
	}
	exec("DELETE FROM platform.temporary_role_lifetime_policy")
	if e := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform.security_audit_event WHERE event_type='TEMPORARY_ROLE_LIFETIME_POLICY_CHANGED' AND details->>'operation'='DELETE' AND details->>'previous_mode'='DEMO')`).Scan(&audit); e != nil || !audit {
		t.Fatalf("policy deletion audit=%v err=%v", audit, e)
	}
	// Missing configuration must revert to the restrictive limit.
	for name := range pools {
		exec(fmt.Sprintf("ALTER ROLE %s VALID UNTIL '%s'", name, time.Now().UTC().Add(3*time.Hour).Format(time.RFC3339)))
	}
	check(false)
	if e := migrations.DownTo(ctx, migrator, dir, 28); e != nil {
		t.Fatal(e)
	}
	if restored := definitions(); restored != original {
		t.Error("Down did not restore original functions")
	}
	check(false)
	if e := migrations.Up(ctx, migrator, dir); e != nil {
		t.Fatal(e)
	}
	check(false)
}
