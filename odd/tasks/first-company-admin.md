# First company administrator

Branch `feature/testing-client-demo`. Local isolated PostgreSQL16 only. Delivery pending complete verification and candidate review.

## Specs

- S1. "Reproducir una empresa existente con supervisor, conductores y dispositivos registrados, pero sin COMPANY_ADMIN habilitado para delegar permisos."
- S2. "implementar un procedimiento seguro, explícito, auditable y de ejecución controlada para su aprovisionamiento inicial, respetando la separación de funciones y la doble aprobación."
- S3. "Registro de su passkey." "Login administrativo." "Step-up WebAuthn." "Concesión de driver.manage al supervisor."
- S4. "Registro de un nuevo conductor." "Generación de invitación." "Enrolamiento y autorización del dispositivo." "Acceso mediante passkey." "Revocación del dispositivo."
- S5. "Verificar aislamiento multiempresa, auditoría, concurrencia, idempotencia y mínimo privilegio."
- S6. "Ejecutar todas las pruebas Go, React, PostgreSQL, migraciones y Docker Compose E2E."
- S7. "No intervenir Ubuntu." "No modificar PostgreSQL DEV persistente." "No modificar migraciones ya publicadas."

## Tasks

- T1 S1-S5 delegated implementation extension, verified. Real registration and lifecycle passed with synthetic cryptographic proofs. Trigger context backstop of interrupted feature.
- T2 S2,S5 delegated independent security verifier, partial. Two source concerns reproduced RED and fixed GREEN by implementation worker. Dynamic independent verdict unavailable. Native review explicitly declined by operator for this candidate. Risk items 2 and 4.
- T3 S6 inline process orchestration, verified. Final Go1.25 suite, PostgreSQL16 up/down/up26, vet/build and React typecheck49tests/build passed. ARM64 Compose E2E final project244 passed and cleaned up.
- T4 S7 deployment documentation complete, publication authorized after checks. Commit excludes preexisting `.gitignore` and `.atl`. One cohesive provisioning unit includes its migration, service, regression tests and operator procedure.

## Log

- L1 2026-11-19. User requests complete initial administrator provisioning and full subsequent driver lifecycle using isolated PostgreSQL16, then commit and push only after satisfactory validation. Prior work base0ff7b12 includes uncommitted migration26 and dual approval implementation. Existing candidate passkey was preloaded in integration test and full new lifecycle was unproven. Ubuntu remains Goose24 and must be preserved.
- L2. Engram resolves workspace and canonical project but rejects reads and saves with unknown_project. Mirror pending. New independent worker and verifier launched. Docker Desktop started hidden after daemon absent. No persistent DB connections attempted.
- L3. Operator selected option2 to omit native review. Provider confirmed declined_this_candidate for target5504ed9ec8e9dbed4775b976b554285ec832e1fc1668d14c84ce0e4ccf0be32d. Source concerns reproduced under controlled locks and fixed in unpublished26. Final full Go1.25 passed with postgres46.312s. Compose E2E final244 exited0 after migration26, synthetic bootstrap/fixture, startup and HTTP check. No Ubuntu execution or persistent DB access. Actual browser and target SCRAM verification remain operational checks. Engram mirror remains unavailable.
