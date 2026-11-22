# Controlled administrative credential recovery

**[P] Do not execute this procedure until the final independent security review and the isolated end-to-end checks have passed and a change window is authorized.** This is a procedure for a future Ubuntu deployment; it does not authorize connecting to or changing that host now. Never use it against `lmlogistics` or an unrelated database.

## Required separation and deployment order

- **[D]** The platform authority verifies the holder's identity through an independent channel, verifies the existing person/account identifiers and current GLOBAL_ADMIN assignment, and records the authorization reference. A different human DBA verifies that evidence and independently approves the same request. Separate PostgreSQL login names alone do **not** prove human independence: the two credentials and their delivery channels must be controlled by different people; the privileged cluster administrator remains a trusted actor.
- **[D]** All four temporary logins must be direct authenticated connections (`session_user`), have no role memberships or inherited privileges, and expire within the database policy ceiling: 30 minutes by default or in production; at most four hours only after an explicit trusted DBA change to `DEMO`. This procedure continues to use 15 minutes. Require a private authenticated SCRAM connection; stop if `trust` is applicable. Treat the token digest as sensitive too: the database boundary consumes the digest. Do not put passwords, recovery tokens or digests, connection strings, or environment files in logs, shell history, tickets, or source control.
- **[D]** Apply Goose 29 **before** enabling the longer demo policy. The binary's authorization and session guards require at least Goose 27 even with `ADMIN_RECOVERY_ENABLED=false`. Stop the old binary during migration. Verify the backup and exact target, migrator identity, owner/memberships and current Goose version first. No DOWN, bootstrap, fixture, modification of existing drivers, or migration rewrite is permitted.
- **[D]** The migrations deliberately grant neither recovery consumption nor candidate creation to the runtime roles. Only after deploying the guarded binary, verifying the expected migration version and completing the independent review may the DBA grant the three narrow functions exclusively to two dedicated temporary application logins. SQL checks their attributes and expiry on every call, including existing connections. Never grant these functions to ordinary runtime roles. Never expose this window on the public listener.
- **[V]** Recovery preserves the existing account and person. The recovery request binds the authorization reference, token hash and identity; an independently authenticated temporary reviewer confirms it. Consumption is atomic and one-time. Registration alone is insufficient: the recovered account must complete a fresh WebAuthn step-up before sensitive operations.

## Deployment on the authorized demo host

**[P]** The operator must independently verify the host, Compose project, database, current schema ownership, role memberships, migrator identity and Goose version. Inventory every database writer, including external jobs and connections. In the authorized maintenance window stop or isolate all writers and verify they cannot write before taking the backup. Keep them isolated through migration. The following starts at Goose 28 and applies only 29. If the actual version differs, stop and verify the migration plan against the actual state. Verify the backup with `pg_restore --list`; do not print `.env.demo`.

**[P]** Before the migration, use a private, independently authenticated read-only SQL session on the verified target and compare the output with the approved inventory. Stop on any mismatch. In particular, the actual connection used by the migration job must be `tp_migrator`, the schema owner must be the expected `tp_owner`, and runtime roles must not inherit owner or migrator privileges. Verify the actual migration-job connection separately; the DBA session below does not prove its effective identity.

```sql
SELECT current_database(), session_user, current_user,
       n.nspname, pg_get_userbyid(n.nspowner) AS schema_owner
  FROM pg_namespace n WHERE n.nspname = 'platform';
SELECT r.rolname, r.rolsuper, r.rolbypassrls, r.rolinherit,
       pg_has_role(r.oid, 'tp_owner', 'MEMBER') AS owner_member,
       pg_has_role(r.oid, 'tp_migrator', 'MEMBER') AS migrator_member
  FROM pg_roles r WHERE r.rolname IN ('tp_migrator','tp_runtime','tp_auth_runtime',
                                      'tp_driver_auth_runtime','tp_bootstrap_runtime');
SELECT version_id, is_applied FROM platform.goose_db_version ORDER BY id DESC LIMIT 1;
```

```bash
set -euo pipefail
cd /home/ubuntu/transportation-demo
compose=(docker compose --env-file .env.demo -p transportation-demo -f compose.demo.yaml)
"${compose[@]}" config --quiet
"${compose[@]}" build migrate platform
before=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$before" = 28
"${compose[@]}" stop platform
# Before proceeding, the operator must isolate and verify every other writer.
# Stop here if that verification cannot be completed.
umask 077
mkdir -p backups
backup="backups/pre-goose29-$(date -u +%Y%m%dT%H%M%SZ).dump"
"${compose[@]}" exec -T db sh -ceu 'PGPASSWORD="$POSTGRES_PASSWORD" exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup"
"${compose[@]}" exec -T db pg_restore --list < "$backup" >/dev/null
"${compose[@]}" run --rm --no-deps migrate up
after=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$after" = 29
"${compose[@]}" up -d --no-deps platform
```

**[D]** If any precondition fails, stop; do not run the new binary against a database older than 27. Retain the prior image and verified backup under the separately approved rollback plan. Never run a destructive database rollback. Confirm that the public administrative endpoints remain closed and use the existing private-proxy, same-origin and RP-ID controls from `FIRST_COMPANY_ADMIN.md`.

### Trusted lifetime policy

**[P]** On the independently verified target, a trusted DBA may use a private authenticated SQL session to select `DEMO` after Goose 29 and independent review. The statement below is an explicit database change, not permission to operate any host now. Production must remain `PRODUCTION`; missing configuration also falls back to 30 minutes. Restore `PRODUCTION` at the end of the demo window. Existing unexpired connections are checked again by the SQL boundaries.

```sql
\set ON_ERROR_STOP on
SELECT current_database(), session_user, current_user;
SELECT policy_key, mode FROM platform.temporary_role_lifetime_policy;
-- Only after confirming the target is the authorized demo database:
UPDATE platform.temporary_role_lifetime_policy SET mode = 'DEMO' WHERE policy_key = 'default';
SELECT event_type, occurred_at, details FROM platform.security_audit_event
 WHERE event_type = 'TEMPORARY_ROLE_LIFETIME_POLICY_CHANGED' ORDER BY occurred_at DESC LIMIT 1;
-- At closure:
UPDATE platform.temporary_role_lifetime_policy SET mode = 'PRODUCTION' WHERE policy_key = 'default';
```

**[D]** Temporary-role operations require `READ COMMITTED`; `REPEATABLE READ` and `SERIALIZABLE` are rejected because their policy snapshot can be stale. **[D]** Policy readers hold a shared table lock until transaction end, including when the row is missing; trusted policy changes wait for those transactions to finish. Keep transactions short.

**[D]** A zero-row update means the policy is missing: stop rather than assume DEMO is enabled. Policy changes require a trusted owner/migrator or DBA; temporary and runtime logins have no table privileges. Do not use runtime GUCs as the policy source. Audit and policy changes are transactional. This ceiling does not extend recovery tokens, step-up or invitation deadlines.

## Establish the temporary authorities

**[P]** The DBA first inspects the verified target in a read-only session with appropriate existing permissions. Compare the returned UUIDs and statuses with the independently verified authorization; no row, a false eligibility result, existing credentials or an identifier collision means stop. Do not print credential material.

```sql
\set ON_ERROR_STOP on
SELECT current_database(), session_user, current_user;
\prompt 'Verified person UUID: ' person_id
\prompt 'Verified account UUID: ' account_id
\prompt 'Proposed normalized identifier: ' identifier
SELECT p.id AS person_id, p.status AS person_status, u.id AS account_id, u.status AS account_status,
       EXISTS (SELECT 1 FROM platform.role_assignment ra JOIN platform.role r ON r.code=ra.role_code
               WHERE ra.person_id=p.id AND ra.role_code='GLOBAL_ADMIN' AND ra.scope_type='PLATFORM'
                 AND ra.lifecycle_status='ACTIVE' AND r.status='ACTIVE' AND ra.valid_from<=clock_timestamp()
                 AND (ra.valid_until IS NULL OR ra.valid_until>clock_timestamp())) AS active_global_admin,
       (SELECT count(*) FROM platform.login_identifier li WHERE li.user_account_id=u.id OR li.normalized_identifier=:'identifier') AS identifier_conflicts,
       (SELECT count(*) FROM platform.password_credential pc WHERE pc.user_account_id=u.id) AS password_credentials,
       (SELECT count(*) FROM platform.authenticator_credential ac WHERE ac.user_account_id=u.id) AS authenticators,
       (SELECT count(*) FROM platform.auth_session s WHERE s.user_account_id=u.id AND s.status='ACTIVE') AS active_sessions
  FROM platform.person p JOIN platform.user_account u ON u.person_id=p.id
 WHERE p.id=:'person_id'::uuid AND u.id=:'account_id'::uuid;
```

**[P]** A privileged DBA, on the verified target only, creates four fresh suffixes with `openssl rand -hex 8` and transfers each SCRAM credential to its respective human over an independent secure channel. In a private `psql -X -W` session, first verify `current_database()`, `session_user` and `current_user`. Substitute the verified database and generated names in the following interactive variables. `\password` prompts without putting the password in the SQL command or shell history.

```sql
\set ON_ERROR_STOP on
\set db_name VERIFIED_DEMO_DATABASE
\set owner_login tp_recovery_owner_0123456789abcdef
\set reviewer_login tp_recovery_review_fedcba9876543210
\set recovery_app tp_recovery_app_0123456789abcdef
\set candidate_app tp_candidate_app_fedcba9876543210
BEGIN;
SET LOCAL password_encryption = 'scram-sha-256';
SELECT format('CREATE ROLE %I LOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION VALID UNTIL %L', :'owner_login', clock_timestamp() + interval '15 minutes') \gexec
SELECT format('CREATE ROLE %I LOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION VALID UNTIL %L', :'reviewer_login', clock_timestamp() + interval '15 minutes') \gexec
SELECT format('CREATE ROLE %I LOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION VALID UNTIL %L', :'recovery_app', clock_timestamp() + interval '15 minutes') \gexec
SELECT format('CREATE ROLE %I LOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION VALID UNTIL %L', :'candidate_app', clock_timestamp() + interval '15 minutes') \gexec
\password :owner_login
\password :reviewer_login
\password :recovery_app
\password :candidate_app
GRANT CONNECT ON DATABASE :"db_name" TO :"owner_login", :"reviewer_login", :"recovery_app", :"candidate_app";
GRANT USAGE ON SCHEMA platform TO :"owner_login", :"reviewer_login", :"recovery_app", :"candidate_app";
GRANT EXECUTE ON FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer) TO :"owner_login";
GRANT EXECUTE ON FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text) TO :"reviewer_login";
GRANT EXECUTE ON FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) TO :"recovery_app";
GRANT EXECUTE ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer), platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) TO :"candidate_app";
COMMIT;
```

**[P]** Before starting the private instance, run the following read-only checks in the DBA session. All three ordinary-role privilege values must be false; all four temporary roles must exist, have no memberships or elevated attributes, and have a finite expiry within the active database policy. Stop if any result differs. The example above uses 15 minutes; after verified `DEMO` activation, an authorized DBA may instead create a role for up to four hours, using the shortest practical duration.

```sql
SELECT has_function_privilege('tp_auth_runtime','platform.consume_admin_recovery(bytea,text,jsonb,uuid)','EXECUTE') AS ordinary_recovery,
       has_function_privilege('tp_runtime','platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer)','EXECUTE') AS ordinary_proposal,
       has_function_privilege('tp_auth_runtime','platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid)','EXECUTE') AS ordinary_candidate;
SELECT r.rolname, r.rolcanlogin AND NOT (r.rolinherit OR r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication)
       AND r.rolvaliduntil > clock_timestamp() AND r.rolvaliduntil <= clock_timestamp() +
           CASE WHEN (SELECT mode FROM platform.temporary_role_lifetime_policy WHERE policy_key='default') = 'DEMO'
                THEN interval '4 hours' ELSE interval '30 minutes' END
       AND NOT EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid) AS safe
FROM pg_roles r WHERE r.rolname IN (:'owner_login', :'reviewer_login', :'recovery_app', :'candidate_app');
```

**[P]** Place the four values `DATABASE_RECOVERY_USER`, `DATABASE_RECOVERY_PASSWORD`, `DATABASE_CANDIDATE_USER`, and `DATABASE_CANDIDATE_PASSWORD` in an operator-owned private environment file with mode `0600`, outside the repository. Supply only the application logins and their independently generated SCRAM passwords. The private instance must not share these credentials with public instances. Check the roles have no memberships, NOINHERIT and no elevated privileges, and their `rolvaliduntil` is finite and within the active policy. Never give the sensitive functions to `tp_runtime` or `tp_auth_runtime`.

**[P]** Start a private instance only after the grants and public-closure checks, using the previously verified private proxy and same WebAuthn origin. Keep the public instance's administrative endpoints disabled:

```bash
"${compose[@]}" run -d --no-deps --env-from-file /SECURE/PATH/recovery.env --name tp-demo-admin-recovery \
  --publish 127.0.0.1:18081:8080 -e PORT=8080 -e LISTEN_HOST=0.0.0.0 \
  -e ADMIN_HTTP_ENABLED=true -e FIRST_COMPANY_ADMIN_ENABLED=true \
  -e ADMIN_RECOVERY_ENABLED=true platform
```

## Two-person recovery and candidate

1. **[D]** The holder generates 32 cryptographically random bytes on a trusted client, retains the base64url-encoded unpadded token privately, and conveys only its SHA-256 hex digest to the platform authority. The holder must not disclose the token to either operator. The request ID is a fresh UUID; the identifier is normalized lowercase. All four identifiers, the reference, and the holder's verified identity must be checked independently.
   On a trusted offline holder-controlled terminal with recording disabled, this command prints the token and digest separately; keep the token out of scrollback, logs and tickets and communicate only the digest:

   ```bash
   python3 -c 'import base64,hashlib,secrets; t=secrets.token_bytes(32); print("TOKEN:",base64.urlsafe_b64encode(t).rstrip(b"=").decode()); print("SHA256:",hashlib.sha256(t).hexdigest())'
   ```
2. **[P]** Connect directly as the temporary platform-authority login; verify `SELECT current_database(), session_user;`. Use interactive `\prompt` for values, and pass the digest—not the token—to the following function. A NULL result is rejection; do not retry with different identity values.

   ```sql
   \prompt 'Request UUID: ' request_id
   \prompt 'Person UUID: ' person_id
   \prompt 'Account UUID: ' account_id
   \prompt 'Normalized identifier: ' identifier
   \prompt 'Authorization reference: ' reference
   \prompt 'SHA-256 token digest in hex: ' token_hash
   SELECT platform.propose_admin_recovery(:'request_id'::uuid, :'person_id'::uuid,
     :'account_id'::uuid, :'identifier', decode(:'token_hash','hex'), :'reference', 600);
   ```

3. **[P]** The independent DBA connects directly as its own temporary reviewer login, verifies `current_database()` and `session_user`, checks the holder and authorization evidence through a separate channel, and enters the same request, person, account and reference:

   ```sql
   \prompt 'Request UUID: ' request_id
   \prompt 'Person UUID: ' person_id
   \prompt 'Account UUID: ' account_id
   \prompt 'Authorization reference: ' reference
   SELECT platform.confirm_admin_recovery(:'request_id'::uuid, :'person_id'::uuid,
     :'account_id'::uuid, :'reference');
   ```

   Only `true` is approval. Expiration or rejection requires a newly verified request; never reuse a token. The holder submits the token and a password chosen by the holder through a trusted private client, with the configured `Origin`, to `POST /api/v1/auth/admin-recovery/consume` using JSON `{"token":"<base64url-token>","password":"<holder-chosen-password>"}`. Do not put those values in a shell command or ticket. A `204` means consumption; a retry must fail.

4. **[P]** The holder logs in, registers a passkey through the registration options/finish endpoints, then completes WebAuthn step-up. Test a sensitive request before step-up: it must be denied. The existing first-company-admin procedure describes the private session, CSRF and step-up flow. Registering a passkey without step-up does not open the guard.
5. **[P]** With that stepped-up GLOBAL_ADMIN session, send `POST /api/v1/admin/company-candidates/invitations` with the session's Origin and CSRF header and body `{"company_id":"<verified-company-uuid>","identifier":"<candidate-identifier>","legal_name":"<candidate-name>","expires_seconds":600}`. Transfer the returned token privately to the candidate; the candidate chooses a separate password and submits `{"token":"<candidate-token>","password":"<candidate-chosen-password>"}` to `POST /api/v1/auth/company-candidates/consume`. Verify the new person and account differ from the GLOBAL_ADMIN and supervisor and initially have no roles. The candidate registers their own passkey. Follow `FIRST_COMPANY_ADMIN.md` for independently reviewed initial COMPANY_ADMIN assignment and the subsequent `driver.manage` delegation to the existing supervisor.

## Close and verify

**[P]** The DBA inspects the audit events and records the authorization reference, exact request and actor identities without credentials or token material. Stop and remove only the verified private instance, then disable all four identified temporary logins and revoke their function, schema and database permissions before removing those exact roles, following the closure pattern in `FIRST_COMPANY_ADMIN.md`. Verify that no session remains and public administrative routes remain closed. Preserve the recovery ledger and audit history; never delete or reset them to retry.

```sql
ALTER ROLE :"recovery_app" NOLOGIN;
ALTER ROLE :"candidate_app" NOLOGIN;
REVOKE EXECUTE ON FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) FROM :"recovery_app";
REVOKE EXECUTE ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer), platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) FROM :"candidate_app";
ALTER ROLE :"owner_login" NOLOGIN;
ALTER ROLE :"reviewer_login" NOLOGIN;
REVOKE EXECUTE ON FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer) FROM :"owner_login";
REVOKE EXECUTE ON FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text) FROM :"reviewer_login";
REVOKE USAGE ON SCHEMA platform FROM :"owner_login", :"reviewer_login", :"recovery_app", :"candidate_app";
REVOKE CONNECT ON DATABASE :"db_name" FROM :"owner_login", :"reviewer_login", :"recovery_app", :"candidate_app";
SELECT usename, count(*) FROM pg_stat_activity
 WHERE usename IN (:'owner_login', :'reviewer_login', :'recovery_app', :'candidate_app') GROUP BY usename;
```

**[P]** All four identities must close their connections. The query must return no rows before the DBA continues; `NOLOGIN` alone does not terminate an existing session. Do not terminate unrelated sessions. Then remove only the four verified roles:

```sql
DROP ROLE :"owner_login", :"reviewer_login", :"recovery_app", :"candidate_app";
```

**[P]** A deployment and real browser ceremony remain unverified until performed in a separately authorized window. Integration tests use only a dedicated disposable PostgreSQL 16 container; synthetic authenticators demonstrate protocol behavior, not hardware attestation or human independence.

## Local verification

**[V]** The dedicated PostgreSQL 16 test migrates synthetic existing data from Goose 24 to 28 and compares complete rows in eleven tables. The recovery integration covers dedicated expiring logins, denial for ordinary runtime roles, an already-open expired connection, single-use consumption and a recovery blocked across expiry. The service-level integration exercises recovery, WebAuthn, the unprivileged candidate, initial company administrator approval, delegation and the driver lifecycle.

**[V]** Go 1.25 tests, vet and build passed, as did React typecheck, 49 tests and build. The final ARM64 Compose E2E reached Goose 28 and passed its health check with a dedicated disposable project. An earlier parallel Go run timed out starting PostgreSQL during ARM64 builds; its sequential retry passed. An initial package retry for the 24-to-28 test failed with truncated diagnostics and passed on repetition; its first failure remains unexplained.
