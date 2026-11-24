# Drayage mobile MVP — Phase A

Branch `feature/testing-client-demo`, base `ec0ffe1`. Local-only; PostgreSQL16 ephemeral. Publish after verification.

## Specs

- S1. "Inspeccionar las tablas, rutas, servicios y permisos existentes." "Identificar cualquier funcionalidad de movimientos que ya esté implementada." "Revisar la separación COMPANY/OPERATION y las políticas RLS." "Documentar el modelo mínimo propuesto." "Identificar campos que deban ser configurables por empresa."
- S2. "Puerto → Yarda con contenedor lleno." "Yarda → Puerto con contenedor vacío." "Yarda → Puerto sin contenedor."
- S3. "Selección del tipo de movimiento." "Formulario móvil sencillo." "Número de contenedor cuando corresponda." "Fecha y hora de registro generadas por el servidor." "Conductor obtenido de la sesión autenticada." "Empresa y operación derivadas de permisos y alcance." "Observaciones opcionales." "Registro persistente en PostgreSQL." "Historial de movimientos propios." "Estados iniciales claramente definidos." "Identificador de operación idempotente, preparado para futura sincronización offline."
- S4. "No aceptar person_id o company_id del cliente sin validación y autorización." "No permitir que un conductor consulte operaciones de otro conductor o empresa."
- S5. "Mantener la interfaz mobile-first, compatible con Android Chrome y Firefox." "Preparar el frontend para incorporar fotografía, GPS y almacenamiento IndexedDB en la Fase B, sin implementar todavía esas funciones."
- S6. "Reutilizar la autenticación y autorización existentes." "Respetar RLS/FORCE RLS." "No ampliar permisos administrativos." "Auditoría de operaciones." "Validaciones de tipo de movimiento." "Idempotencia y protección ante envíos repetidos." "Aislamiento COMPANY/OPERATION." "No introducir efectos en los flujos existentes de passkeys y dispositivos."
- S7. "Registro de los tres movimientos." "Validación de campos condicionales." "Conductor sin permisos." "Empresa y operación no autorizadas." "Aislamiento entre conductores." "Envíos duplicados." "Persistencia e historial." "Migraciones PostgreSQL efímeras." "Go test, vet y build." "React tests, typecheck y build." "Docker Compose E2E aislado cuando sea posible."
- S8. "Trabajar exclusivamente en el entorno local de Codex." "No intervenir Ubuntu ni PostgreSQL DEV." "No modificar las migraciones existentes." "No ejecutar fixtures o bootstrap sobre bases persistentes." "No realizar merge a main." "Implementar, probar y publicar la Fase A en feature/testing-client-demo."
- S9. "Documentar las migraciones nuevas y el despliegue seguro." "Informar las decisiones de modelo de datos y los campos funcionales que deben confirmarse antes de la Fase B."

## Tasks

- T1 S1 read-only mapping, delegated, pending.
- T2 S2-S6 design, implementation and documentation, in progress; security, concurrency and migration risk; final verification pending.
- T3 S7 integration and independent security verification, in progress; parent owns independent verification.
- T4 S8-S9 validation and publication, pending. Parent owns publication. Preserve `.gitignore` and `.atl`.

## Log

- L1 2026-11-23. User requested the first mobile operational Drayage MVP, three movement types and a server-derived tenant/driver boundary, preserving the original projects and existing authentication. Branch base `ec0ffe1`. Engram mirror pending because project lookup returns `unknown_project`.
- L2 2026-11-23. Parent authorized `cmd/platform/main.go` for service wiring. Proposed design recorded in `docs/implementation/DRAYAGE_PHASE_A_DESIGN.md`. Docker Desktop Linux endpoint is unavailable; no PostgreSQL integration, concurrency, RLS or Compose proof is available. No Ubuntu or persistent DEV access. T2–T4 remain pending; no source or migration changes were made.
- L3 2026-11-23. Baseline `pnpm --dir web typecheck` passed; `pnpm --dir web test` passed (5 files, 49 tests). `go test -short ./...` failed: four PostgreSQL integration tests still require the unavailable Docker daemon; other reported packages passed. These are baseline checks, not Phase A verification.
- L4 2026-11-23. Docker Desktop endpoint verified available with escalation (server 29.8.1, linux/amd64). Implemented migration 30, movement API, mobile UI and tests. A PostgreSQL 16 owned ephemeral harness verified real DRIVER login, activation denial, missing permission, all movement types, repeat and concurrent idempotency, audit, FORCE RLS, no runtime table access and cross-driver/company/operation history; final migration rerun pending. Full Go suite passed before final test and SQL edits; focused Go and HTTP tests passed. Frontend typecheck, build and 51 tests passed. Compose ARM64 running. Independent verification remains with parent; no publication or commit performed.
