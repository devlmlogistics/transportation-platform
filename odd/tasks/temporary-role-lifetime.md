# Trusted temporary role lifetime

Branch `feature/testing-client-demo`, base `7a9499d`. PostgreSQL16 ephemeral only. Explicit user authorizes publication after validation.

## Specs

- S1. "DEMO / DESARROLLO: Vigencia máxima de roles temporales: 4 horas." "PRODUCCIÓN: Mantener el máximo actual de 30 minutos." "Comportamiento restrictivo por defecto."
- S2. "La política debe estar controlada desde PostgreSQL mediante configuración de confianza, no mediante variables manipulables por el runtime o el cliente."
- S3. "Recuperación del GLOBAL_ADMIN." "Aprovisionamiento del candidato COMPANY_ADMIN." "Confirmación del primer COMPANY_ADMIN."
- S4. "Mantener sin cambios" doble aprobación, WebAuthn/step-up, tokens, auditoría, RLS/FORCE RLS, expiración en cada llamada, revocación, mínimo privilegio y canal privado.
- S5. "No permitir que los roles temporales modifiquen la política de duración." "Registrar los cambios de política en auditoría."
- S6. "Crear una nueva migración Goose 29 si corresponde. No modificar migraciones existentes."
- S7. "Roles de 4 horas admitidos en DEMO." "Roles de 4 horas rechazados en PRODUCCIÓN." "Configuración ausente o inválida: comportamiento restrictivo." "Roles expirados rechazados incluso cuando mantienen conexiones abiertas." "Imposibilidad de alterar la política sin autorización."
- S8. "Pruebas Go, React, PostgreSQL 16 y Compose ARM64." "Actualizar AGENTS.md y la documentación de recuperación administrativa." "Entregar el procedimiento exacto para actualizar Ubuntu de Goose 28 a 29 conservando los datos existentes."
- S9. "No intervenir Ubuntu ni PostgreSQL DEV persistente. No realizar merge a main. Publicar los cambios una vez validados."

## Tasks

- T1 S1-S5 read-only mapping completed in preceding investigation.
- T2 S1-S7 inline implementation complete; PostgreSQL privilege/security/concurrency high risk; independent verification coordinated by parent; worker must not commit.
- T3 S7-S8 PostgreSQL 16 integration passed; ARM64 Compose and independent review pending, review coordinated by parent.
- T4 S8-S9 documentation updated; delivery checks pending; exclude `.gitignore` and `.atl`; parent owns Git and publication after validation.

## Log

- L7. Parent final Go 1.25 suite `go test -p 1 ./... -count=1`, `go vet ./...` and Go build passed. ARM64 Compose E2E project 849 reached Goose 29 and passed. Frontend typecheck, full 49 tests and build passed after one earlier transient polling assertion failure; the affected isolated test also passed on retry. Security review prompted additional snapshot and concurrent policy tightening tests: REPEATABLE READ and SERIALIZABLE fail closed, while READ COMMITTED readers serialize policy updates via a transaction-held shared table lock, including the absent-row case. Independent review observed no reproduced blocker and verified PostgreSQL tests; it notes that long reader transactions can delay policy changes. No Ubuntu or persistent DEV access. Engram mirror remains pending.

- L1 2026-11-21. User requests trusted database-controlled demo/development four-hour ceiling and production thirty-minute default for all three existing authorization boundaries, without changing double approval or tokens. No Ubuntu or persistent DEV access.
- L2. Workspace on `feature/testing-client-demo` at `7a9499d`, preexisting `.gitignore` modification and `.atl/` untracked. Engram project resolved but returns `unknown_project`; mirror pending.
- L3. User authorized T2–T4 within listed edit surfaces; this worker must not subdelegate or perform Git commit/push, and must not access Ubuntu or persistent databases. Publication after validation remains authorized for the parent. Goose 29 adds a database-owned restrictive policy, transactional change audit and restores the original functions on Down. RED: focused PostgreSQL test failed on missing policy at Goose 28. GREEN: initial expanded focused test passed against a dedicated PostgreSQL 16 container; additional post-lock expiry coverage and full checks are pending. The parent owns independent review and Engram coordination.
- L4. PostgreSQL 16 focused integration passed including policy default/DEMO, boundaries, unsafe writes, audit, 28→29 preservation, Down restoration, Up again, expired open connections and reviewer expiration during a confirmed lock wait. `go test -p 1 ./...` and `go vet ./...` passed. Frontend typecheck, 49 tests and build passed locally; parent reports an earlier intermittent polling timeout and passing isolated test/retry. ARM64 Compose is running through Git Bash without Ubuntu access.
- L5. The targeted first-company-admin service integration passed with DEMO logins valid for 3h59m across real recovery, candidate and first-admin operations; production policy is restored after that test. The focused PostgreSQL test also verifies policy deletion audit. The full Go suite passed before this final test-only extension, which was rerun separately.
- L6. Independent reviewer found no reproduced blocker but requested more proof. In isolated PostgreSQL 16, complete row snapshots now compare 28→29 for identities, credentials, scoped role assignments, sessions, challenges, recovery tokens, candidate invitations and first-admin requests; the focused upgrade test passed. The policy test passed with a synthetic audit-insert failure proving policy rollback, and with confirmed advisory-lock waits followed by DEMO→PRODUCTION proving the four-hour reviewer and recovery owner are rejected without creating a recovery request. No SQL correction was needed. The parent owns Git and the user-authorized publication after validation.
