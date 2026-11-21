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
	for _, role := range []string{"SUPERVISOR", "DRIVER"} {
		person, account := uuid.New(), uuid.New()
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
	if err := migrations.Up(ctx, migrator, source); err != nil {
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
}
