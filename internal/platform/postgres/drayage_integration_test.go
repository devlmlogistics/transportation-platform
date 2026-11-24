package postgres

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"transportation-platform/internal/application/auth"
)

func testDrayageMovements(t *testing.T, ctx context.Context, runtime, admin *pgxpool.Pool, driver, activation []byte, f foundationFixture) {
	t.Helper()
	call := func(token []byte, action string, key uuid.UUID, kind, container, notes string) string {
		var raw []byte
		err := runtime.QueryRow(ctx, `SELECT platform.drayage_movements($1,$2,$3,$4,$5,$6)`, auth.HashSessionToken(token), action, key, kind, container, notes).Scan(&raw)
		if err != nil {
			t.Errorf("movement call: %v", err)
			return "ERROR"
		}
		var result struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Errorf("movement response: %v", err)
		}
		return result.Status
	}
	key := uuid.New()
	forged := append([]byte(nil), driver...)
	forged[0] ^= 0x01
	for _, action := range []string{"list", "create"} {
		if status := call(forged, action, uuid.New(), "YARD_TO_PORT_NO_CONTAINER", "", "forged"); status != "FORBIDDEN" {
			t.Fatalf("forged token %s status=%s", action, status)
		}
	}
	if status := call(activation, "list", uuid.Nil, "", "", ""); status != "FORBIDDEN" {
		t.Fatalf("activation status=%s", status)
	}
	if _, err := admin.Exec(ctx, `DELETE FROM platform.role_assignment WHERE person_id=$1 AND role_code='DRIVER' AND company_id=$2 AND company_operation_id=$3`, f.PersonADriver, f.CompanyA, f.OperationA); err != nil {
		t.Fatal(err)
	}
	if status := call(driver, "list", uuid.Nil, "", "", ""); status != "FORBIDDEN" {
		t.Fatalf("without permission status=%s", status)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type,company_id,company_operation_id) VALUES($1,$2,'DRIVER','OPERATION',$3,$4)`, uuid.New(), f.PersonADriver, f.CompanyA, f.OperationA); err != nil {
		t.Fatal(err)
	}
	if status := call(driver, "create", key, "PORT_TO_YARD_FULL", "ABCD1234567", ""); status != "CREATED" {
		t.Fatalf("create status=%s", status)
	}
	if status := call(driver, "create", key, "PORT_TO_YARD_FULL", "ABCD1234567", ""); status != "OK" {
		t.Fatalf("retry status=%s", status)
	}
	if status := call(driver, "create", key, "PORT_TO_YARD_FULL", "DIFFERENT", ""); status != "CONFLICT" {
		t.Fatalf("conflict status=%s", status)
	}
	for _, input := range []struct{ kind, container string }{{"YARD_TO_PORT_EMPTY", "ABCD1234567"}, {"YARD_TO_PORT_NO_CONTAINER", ""}} {
		if status := call(driver, "create", uuid.New(), input.kind, input.container, ""); status != "CREATED" {
			t.Fatalf("%s status=%s", input.kind, status)
		}
	}
	concurrentKey := uuid.New()
	var wg sync.WaitGroup
	statuses := make(chan string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses <- call(driver, "create", concurrentKey, "YARD_TO_PORT_NO_CONTAINER", "", "")
		}()
	}
	wg.Wait()
	close(statuses)
	counts := map[string]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts["CREATED"] != 1 || counts["OK"] != 1 {
		t.Fatalf("concurrent results=%v", counts)
	}
	conflictKey := uuid.New()
	start := make(chan struct{})
	statuses = make(chan string, 2)
	for _, notes := range []string{"first payload", "second payload"} {
		wg.Add(1)
		go func(notes string) {
			defer wg.Done()
			<-start
			statuses <- call(driver, "create", conflictKey, "YARD_TO_PORT_NO_CONTAINER", "", notes)
		}(notes)
	}
	close(start)
	wg.Wait()
	close(statuses)
	counts = map[string]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts["CREATED"] != 1 || counts["CONFLICT"] != 1 {
		t.Fatalf("concurrent different payload results=%v", counts)
	}
	var conflictMovements, conflictAudits int
	var savedNotes string
	if err := admin.QueryRow(ctx, `SELECT count(*), COALESCE(min(m.observations), ''), count(a.id)
		FROM platform.drayage_movement m LEFT JOIN platform.drayage_movement_audit a ON a.movement_id=m.id
		WHERE m.company_id=$1 AND m.company_operation_id=$2 AND m.person_id=$3 AND m.idempotency_key=$4`,
		f.CompanyA, f.OperationA, f.PersonADriver, conflictKey).Scan(&conflictMovements, &savedNotes, &conflictAudits); err != nil {
		t.Fatal(err)
	}
	if conflictMovements != 1 || conflictAudits != 1 || (savedNotes != "first payload" && savedNotes != "second payload") {
		t.Fatalf("concurrent different payload persisted movements=%d audits=%d notes=%q", conflictMovements, conflictAudits, savedNotes)
	}
	var movements, audits int
	if err := admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform.drayage_movement),(SELECT count(*) FROM platform.drayage_movement_audit)`).Scan(&movements, &audits); err != nil {
		t.Fatal(err)
	}
	if movements != 5 || audits != 5 {
		t.Fatalf("movements=%d audit=%d", movements, audits)
	}
	otherOperation := uuid.New()
	if _, err := admin.Exec(ctx, `INSERT INTO platform.company_operation(id,company_id,operation_type_code) VALUES($1,$2,'TRANSPORTATION')`, otherOperation, f.CompanyA); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ company, operation, person uuid.UUID }{
		{f.CompanyA, f.OperationA, f.PersonASupervisor},
		{f.CompanyB, f.OperationB, f.PersonBAdmin},
		{f.CompanyA, otherOperation, f.PersonADriver},
	} {
		if _, err := admin.Exec(ctx, `INSERT INTO platform.drayage_movement(company_id,company_operation_id,person_id,idempotency_key,movement_type,observations) VALUES($1,$2,$3,$4,'YARD_TO_PORT_NO_CONTAINER','other-private-record')`, entry.company, entry.operation, entry.person, uuid.New()); err != nil {
			t.Fatal(err)
		}
	}
	var history []byte
	if err := runtime.QueryRow(ctx, `SELECT platform.drayage_movements($1,'list',NULL,'','','')`, auth.HashSessionToken(driver)).Scan(&history); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Movements []struct {
			Observations string `json:"observations"`
		} `json:"movements"`
	}
	if err := json.Unmarshal(history, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Movements) != 5 {
		t.Fatalf("history count=%d", len(result.Movements))
	}
	for _, m := range result.Movements {
		if m.Observations == "other-private-record" {
			t.Fatal("cross-driver or cross-company record leaked")
		}
	}
	if _, err := runtime.Exec(ctx, `SELECT * FROM platform.drayage_movement`); err == nil {
		t.Fatal("runtime can read movement table directly")
	}
	var rls, forced bool
	if err := admin.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid='platform.drayage_movement'::regclass`).Scan(&rls, &forced); err != nil || !rls || !forced {
		t.Fatalf("RLS enabled=%v forced=%v err=%v", rls, forced, err)
	}
	var deviceID uuid.UUID
	if err := admin.QueryRow(ctx, `SELECT device_authorization_id FROM platform.auth_session WHERE token_hash=$1 AND status='ACTIVE'`, auth.HashSessionToken(driver)).Scan(&deviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `UPDATE platform.device_authorization SET status='REVOKED', reason='drayage-test' WHERE id=$1 AND status='ACTIVE'`, deviceID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(context.Background(), `UPDATE platform.device_authorization SET status='ACTIVE', reason=NULL WHERE id=$1 AND status='REVOKED'`, deviceID); err != nil {
			t.Errorf("restore test device: %v", err)
		}
	}()
	for _, action := range []string{"list", "create"} {
		if status := call(driver, action, uuid.New(), "YARD_TO_PORT_NO_CONTAINER", "", "revoked"); status != "FORBIDDEN" {
			t.Fatalf("revoked device %s status=%s", action, status)
		}
	}
	var afterDeniedMovements, afterDeniedAudits int
	if err := admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform.drayage_movement), (SELECT count(*) FROM platform.drayage_movement_audit)`).Scan(&afterDeniedMovements, &afterDeniedAudits); err != nil {
		t.Fatal(err)
	}
	if afterDeniedMovements != 8 || afterDeniedAudits != 5 {
		t.Fatalf("denied requests changed data: movements=%d audits=%d", afterDeniedMovements, afterDeniedAudits)
	}
	if _, err := admin.Exec(ctx, `UPDATE platform.device_authorization SET status='ACTIVE', reason=NULL WHERE id=$1 AND status='REVOKED'`, deviceID); err != nil {
		t.Fatal(err)
	}
	if status := call(driver, "list", uuid.Nil, "", "", ""); status != "OK" {
		t.Fatalf("restored device status=%s", status)
	}
}
