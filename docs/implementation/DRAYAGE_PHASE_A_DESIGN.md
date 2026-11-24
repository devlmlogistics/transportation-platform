# Drayage Phase A: security and data boundaries

[D] Phase A adds a driver-owned movement record, not a universal job model.
The implementation remains subject to integration and independent security
verification before delivery.

## Verified starting point

- [V] The platform distinguishes company and operation membership, and the
  existing tenant transaction sets company-level RLS context. That context
  alone does not establish ownership of a driver movement.
- [V] The DRIVER session is distinct from DRIVER_ACTIVATION. The existing
  resolver validates the session and device authorization, while the HTTP
  mutation boundary checks Origin and CSRF.
- [V] The existing permission catalog does not grant a movement permission to
  DRIVER. A new operation-scoped permission must be explicit and independently
  enforced; granting administrative permissions is not necessary.
- [V] The composition root constructs the authentication repository and router
  dependencies in `cmd/platform/main.go`. The parent authorized adding that
  file to the edit surface for wiring the new service.

## Movement contract

| Concern | Decision proposal |
| --- | --- |
| Ownership | Derive person, company and operation from the validated DRIVER session; never trust client identity fields. Require an active DRAYAGE operation and active memberships. |
| Types | Port to yard with full container; yard to port with empty container; yard to port without container. Require a container number for the first two and reject one for the third. |
| Stored fields | Server ID and timestamp, company, operation, driver, type, optional observations, conditional container number, initial status, and client-generated idempotency key. |
| Idempotency | Enforce a database uniqueness boundary per company, operation, driver and key. Identical concurrent retries return the same record; conflicting payloads reject without creating another record or audit entry. |
| Read scope | History returns the authenticated driver's records within the authorized company and operation. |
| Database | Use a new Goose 30 migration, FORCE RLS, narrowly scoped database privileges and transactional audit. Do not modify previous migrations. |
| Session safety | Resolve a real DRIVER session and revalidate authorization at the persistence boundary; reject activation, expired, revoked, displaced or unauthorized sessions. Define and test concurrency with revocation rather than relying solely on an earlier HTTP check. |
| HTTP | Use the existing session cookie and Origin/CSRF mutation checks; do not add JWT. Reject unknown identity fields and validate request size and values. |
| Mobile | Provide a mobile-first online form and own-history view; do not add photo, GPS, operational IndexedDB or offline synchronization in Phase A. |

## HTTP contract

[D] `GET /api/v1/driver/movements` returns `{status, movements}` for the
session's own scope. `POST` accepts `idempotency_key` (UUID), `type`,
`container_number` and `observations`; identity and scope fields are rejected.
A successful first write returns 201, an identical retry returns 200, and
reuse with different data returns 409. Mutations require the existing trusted
Origin and CSRF cookie/header validation. API responses are `no-store`.

[D] Goose 30 installs the operation-scoped `drayage.movement.own` permission
for the existing DRIVER role and the narrow database function. Runtime roles
cannot directly access the movement or audit tables. A valid DRIVER session
without that operation-level role or explicit grant is denied.

[P] Operators must verify the target database, current Goose version, owner and
role memberships and a restorable backup before explicitly applying Goose UP.
Use the approved deployment procedure; never point the harness at an existing
database. No automatic migration runs on application startup.

## Open product details

[P] Confirm before Phase B whether container-number format, maximum observation
length, status vocabulary, time zone display, locations, and other operational
fields need company-specific configuration. Defaults must not be presented as
established business rules.

## Verification and deployment

[P] Verify migration, RLS, grants, revocation, cross-driver and cross-operation
isolation, audit atomicity and concurrent idempotency using only the project's
owned ephemeral PostgreSQL 16 harness. Run Go and frontend checks and an
isolated ARM64 Compose scenario where an authorized local engine is available.
Apply Goose UP explicitly only after validating the target and migrator identity;
never run migrations on startup or use persistent DEV as a test fixture.

[V] The local Docker Desktop endpoint subsequently became available. The
foundation harness applied and reversed Goose 30 in an owned PostgreSQL 16
container. The complete sequential Go suite, vet and build passed; React
typecheck, build and 51 tests passed; the ARM64 Compose E2E reached Goose 30
and passed with its own disposable PostgreSQL. Independent PostgreSQL tests
cover a tampered token, device revocation and conflicting concurrent retries.
An initial independent test attempt failed during enrollment with `no rows in
result set`; its repeat passed and that initial failure is not explained.
No Ubuntu or persistent development database was accessed. The SQL boundary
performs driver and operation isolation; owner-level RLS alone is not a
per-driver policy.

## Controlled future deployment

[P] Use the authorized demo host only after confirming the target database,
`tp_migrator`, schema ownership, role memberships, Goose 29 and a maintenance
window. Inventory and isolate every database writer before the backup and keep
them isolated through migration. Do not run a fixture, bootstrap or DOWN on the
existing database. In `/home/ubuntu/transportation-demo`, after updating the
approved branch, an operator may use the following commands. A separate
read-only verification of the actual migrator identity and all writers is a
precondition, not performed by the shell commands.

```bash
set -euo pipefail
cd /home/ubuntu/transportation-demo
compose=(docker compose --env-file .env.demo -p transportation-demo -f compose.demo.yaml)
"${compose[@]}" config --quiet
"${compose[@]}" build migrate platform
before=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$before" = 29
"${compose[@]}" stop platform
# Isolate and verify all other database writers before continuing.
umask 077
mkdir -p backups
backup="backups/pre-goose30-$(date -u +%Y%m%dT%H%M%SZ).dump"
"${compose[@]}" exec -T db sh -ceu 'PGPASSWORD="$POSTGRES_PASSWORD" exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup"
"${compose[@]}" exec -T db pg_restore --list < "$backup" >/dev/null
"${compose[@]}" run --rm --no-deps migrate up
after=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$after" = 30
"${compose[@]}" up -d --no-deps platform
```

[P] Verify the HTTP health check, an authorized driver's three movement types,
duplicate submission and own history, and denial for another scope. Preserve
the previous application image for binary rollback and retain Goose 30 and the
captured data. Any database restoration requires its own authorized recovery
decision.
