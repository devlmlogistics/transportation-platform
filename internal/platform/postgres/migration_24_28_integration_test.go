package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"transportation-platform/internal/application/auth"
	"transportation-platform/internal/platform/migrations"
	"transportation-platform/internal/platform/testdb"
)

// TestMigration24To28PreservesExistingData uses only the testdb-owned container.
// It begins at 24 with existing identities and credentials, rather than seeding
// an already migrated 28 database.
func TestMigration24To28PreservesExistingData(t *testing.T) {
	if testing.Short() {
		t.Skip("requires an isolated PostgreSQL 16 container")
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
	admin, err := sql.Open("pgx", h.AdminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	// Give Goose only the original files through 24; the source migrations are
	// never modified and no DOWN migration is executed.
	source := filepath.Join(root, "db", "migrations")
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	first := t.TempDir()
	copied := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(name, "%06d_", &n); err != nil {
			t.Fatal(err)
		}
		if n < 1 || n > 24 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(first, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		copied++
	}
	if copied != 24 {
		t.Fatalf("expected 24 initial migrations, found %d", copied)
	}
	if err := migrations.Up(ctx, migrator, first); err != nil {
		t.Fatal(err)
	}
	version, err := migrations.Version(ctx, migrator)
	if err != nil || version != 24 {
		t.Fatalf("initial Goose version=%d err=%v", version, err)
	}
	var serverVersion int
	if err := admin.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&serverVersion); err != nil || serverVersion/10000 != 16 {
		t.Fatalf("PostgreSQL server version=%d err=%v", serverVersion, err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	company, operation := uuid.New(), uuid.New()
	exec(`INSERT INTO platform.company(id,slug,legal_name) VALUES($1,'upgrade-24','Synthetic upgrade company')`, company)
	exec(`INSERT INTO platform.company_operation(id,company_id,operation_type_code,status) VALUES($1,$2,'DRAYAGE','ACTIVE')`, operation, company)
	hash, params, err := auth.HashPassword("synthetic unique test password")
	if err != nil {
		t.Fatal(err)
	}
	var supervisorPerson, supervisorAccount, driverAccount uuid.UUID
	for _, role := range []string{"SUPERVISOR", "DRIVER"} {
		person, account := uuid.New(), uuid.New()
		if role == "SUPERVISOR" {
			supervisorPerson, supervisorAccount = person, account
		} else {
			driverAccount = account
		}
		exec(`INSERT INTO platform.person(id,legal_name) VALUES($1,$2)`, person, "Synthetic "+role)
		exec(`INSERT INTO platform.user_account(id,person_id,status) VALUES($1,$2,'ACTIVE')`, account, person)
		exec(`INSERT INTO platform.login_identifier(id,user_account_id,normalized_identifier) VALUES($1,$2,$3)`, uuid.New(), account, strings.ToLower(role)+"@upgrade.test")
		exec(`INSERT INTO platform.password_credential(id,user_account_id,purpose,password_hash,kdf_name,kdf_parameters) VALUES($1,$2,'LOGIN',$3,'argon2id',$4)`, uuid.New(), account, hash, params)
		exec(`INSERT INTO platform.company_membership(id,company_id,person_id,status) VALUES($1,$2,$3,'ACTIVE')`, uuid.New(), company, person)
		exec(`INSERT INTO platform.operation_membership(id,company_id,company_operation_id,person_id,status) VALUES($1,$2,$3,$4,'ACTIVE')`, uuid.New(), company, operation, person)
		exec(`INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type,company_id,company_operation_id) VALUES($1,$2,$3,'OPERATION',$4,$5)`, uuid.New(), person, role, company, operation)
		if role == "DRIVER" {
			exec(`INSERT INTO platform.driver_profile(id,person_id) VALUES($1,$2)`, uuid.New(), person)
		}
		if role == "SUPERVISOR" {
			exec(`INSERT INTO platform.authenticator_credential(id,user_account_id,credential_id,public_key) VALUES($1,$2,$3,$4)`, uuid.New(), account, []byte("synthetic-passkey-credential"), []byte("synthetic-public-key"))
		}
	}
	tables := map[string]int{"company": 1, "company_operation": 1, "person": 2, "user_account": 2, "login_identifier": 2, "password_credential": 2, "authenticator_credential": 1, "company_membership": 2, "operation_membership": 2, "role_assignment": 2, "driver_profile": 1}
	snapshot := func() map[string]string {
		t.Helper()
		result := make(map[string]string, len(tables))
		for table, expected := range tables {
			var count int
			var rows string
			// Table names are constants defined above, not external input.
			err := admin.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*), coalesce(jsonb_agg(to_jsonb(t) ORDER BY t.id), '[]'::jsonb)::text FROM platform.%s t`, table)).Scan(&count, &rows)
			if err != nil || count != expected {
				t.Fatalf("%s: count=%d expected=%d err=%v", table, count, expected, err)
			}
			result[table] = rows
		}
		return result
	}
	before := snapshot()
	// Keep this preservation test scoped to the published 24-to-28 upgrade.
	through28 := t.TempDir()
	entries, err = os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() >= "000029" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(through28, entry.Name()), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrations.Up(ctx, migrator, through28); err != nil {
		t.Fatal(err)
	}
	version, err = migrations.Version(ctx, migrator)
	if err != nil || version != 28 {
		t.Fatalf("final Goose version=%d err=%v", version, err)
	}
	after := snapshot()
	for table, want := range before {
		if after[table] != want {
			t.Errorf("%s rows changed during 24 -> 28 upgrade", table)
		}
	}
	// At version 28 add representative scoped sessions and live authorization
	// artifacts, then compare complete rows, including token hashes and secrets.
	session := uuid.New()
	exec(`INSERT INTO platform.auth_session(id,user_account_id,token_hash,csrf_secret_hash,idle_expires_at,absolute_expires_at,session_epoch,active_company_id,active_operation_id)
		SELECT $1,id,decode(repeat('11',32),'hex'),decode(repeat('22',32),'hex'),now()+interval '30 minutes',now()+interval '1 hour',session_epoch,$3,$4 FROM platform.user_account WHERE id=$2`, session, supervisorAccount, company, operation)
	exec(`INSERT INTO platform.auth_challenge(id,purpose,user_account_id,challenge_hash,session_data,session_data_format,binding_hash,expires_at,session_id)
		VALUES($1,'STEP_UP',$2,decode(repeat('33',32),'hex'),decode('abcd','hex'),'synthetic',decode(repeat('44',32),'hex'),now()+interval '5 minutes',$3)`, uuid.New(), supervisorAccount, session)
	exec(`INSERT INTO platform.admin_credential_recovery(id,person_id,user_account_id,normalized_identifier,token_hash,authorization_reference,proposed_by,status,created_at,expires_at)
		VALUES($1,$2,$3,'synthetic-recovery@upgrade.test',decode(repeat('55',32),'hex'),'synthetic-case','synthetic-owner','PENDING',now(),now()+interval '5 minutes')`, uuid.New(), supervisorPerson, supervisorAccount)
	exec(`INSERT INTO platform.company_candidate_invitation(id,company_id,proposer_account_id,proposer_person_id,proposer_session_id,proposer_session_hash,identifier,legal_name,token_hash,created_at,expires_at)
		VALUES($1,$2,$3,$4,$5,decode(repeat('11',32),'hex'),'synthetic-candidate@upgrade.test','Synthetic candidate',decode(repeat('66',32),'hex'),now(),now()+interval '5 minutes')`, uuid.New(), company, supervisorAccount, supervisorPerson, session)
	exec(`INSERT INTO platform.first_company_admin_request(id,company_id,target_account_id,proposed_by,proposal_session_id,created_at,expires_at)
		VALUES($1,$2,$3,$4,$5,now(),now()+interval '5 minutes')`, uuid.New(), company, driverAccount, supervisorAccount, session)
	for _, table := range []string{"auth_session", "auth_challenge", "admin_credential_recovery", "company_candidate_invitation", "first_company_admin_request"} {
		tables[table] = 1
	}
	before29 := snapshot()
	through29 := t.TempDir()
	entries, err = os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() >= "000030" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(through29, entry.Name()), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrations.Up(ctx, migrator, through29); err != nil {
		t.Fatal(err)
	}
	version, err = migrations.Version(ctx, migrator)
	if err != nil || version != 29 {
		t.Fatalf("final Goose version=%d err=%v", version, err)
	}
	after29 := snapshot()
	for table, want := range before29 {
		if after29[table] != want {
			t.Errorf("%s rows changed during 28 -> 29 upgrade", table)
		}
	}
}
