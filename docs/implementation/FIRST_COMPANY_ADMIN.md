# Aprovisionamiento inicial de COMPANY_ADMIN

[V] El bootstrap de plataforma crea un GLOBAL_ADMIN y tiene su propio cierre irreversible. La invitación administrativa autentica una identidad, pero no crea autoridad COMPANY. La delegación ordinaria excluye COMPANY_ADMIN. Por eso una empresa sin administrador activo no puede resolver la primera asignación con esas rutas.

[V] Goose 000026 agrega un registro con RLS/FORCE RLS y dos fronteras de aprobación. La migración no crea cuentas, credenciales, roles de inicio de sesión ni asignaciones. El runtime público conserva la configuración actual. La ruta de propuesta exige ADMIN_HTTP, WebAuthn y la activación explícita de `FIRST_COMPANY_ADMIN_ENABLED` en la instancia privada.

[D] Goose 000029 aplica al login revisor la misma política confiable que a recovery: 30 minutos por defecto y en producción; hasta cuatro horas sólo cuando un DBA configura explícitamente `DEMO`. La solicitud sigue caducando como máximo en cinco minutos. La actualización 28→29 y el cambio auditado de política se describen en [recuperación administrativa](ADMIN_CREDENTIAL_RECOVERY.md); no autorizan intervención remota.

[D] La revisión usa `READ COMMITTED`; `REPEATABLE READ` y `SERIALIZABLE` se rechazan para evitar una política obsoleta. [D] Un bloqueo compartido de tabla serializa los cambios confiables con las operaciones hasta el fin de la transacción, incluso si falta la fila; mantenga las transacciones breves.

| Aprobación | Identidad y prueba | Resultado |
| --- | --- | --- |
| Propuesta | GLOBAL_ADMIN activo con step-up vigente en la sesión exacta | Solicitud vinculada a empresa y cuenta, sin autoridad empresarial |
| Confirmación | Operador independiente autenticado como un login PostgreSQL temporal con EXECUTE explícito | Una asignación COMPANY_ADMIN auditada y consumo irreversible |

[V] La solicitud caduca como máximo en cinco minutos y antes si caduca el step-up o la sesión de origen. La confirmación verifica la empresa, la cuenta y el ID exactos, vuelve a evaluar al proponente y la elegibilidad del destinatario, y toma bloqueos por empresa y login revisor. El mismo login puede confirmar una sola solicitud y recuperar idempotentemente el mismo resultado durante su vigencia. Una empresa que ya consumió su alta inicial conserva ese cierre después de revocar el rol. La presencia de un COMPANY_ADMIN activo con cuenta, persona y membresía vigentes bloquea este mecanismo, aunque ese administrador deba recuperar sus credenciales.

[V] La nueva autoridad queda limitada a una cuenta distinta del proponente. Debe existir, estar activa, pertenecer a la empresa y tener identificador, credencial LOGIN y passkey activos. La concesión posterior de `driver.manage` reutiliza Goose 25 y exige otro actor distinto del supervisor destinatario. El rol SQL de revisión no tiene acceso directo a tablas de la aplicación ni capacidad de usar el API como administrador. El alta registra proponente, cuenta destinataria, empresa, solicitud, asignación y login de revisión. Las denegaciones de revisión autorizada se guardan como eventos separados del resultado del grant. Cookies, tokens y material criptográfico quedan fuera del registro.

[D] La independencia humana es un control operativo. Identificar en el cambio a dos personas distintas. El GLOBAL_ADMIN usa su propia sesión. El revisor controla una credencial temporal de PostgreSQL que el proponente no recibe y comprueba identidad, consentimiento, empresa y cuenta antes de confirmar. Los administradores del clúster siguen siendo una frontera de confianza. La base identifica al segundo actor con `session_user`, que no se puede sustituir con el payload o con SET ROLE.

## Requisitos para Ubuntu

[P] Verificar en modo de sólo lectura que existe un GLOBAL_ADMIN capaz de completar step-up y una **cuenta candidata distinta del proponente y del supervisor**. La cuenta candidata debe cumplir los requisitos anteriores. Usar el inventario de [delegación](DRIVER_MANAGEMENT_DELEGATION.md) para estados, roles y credenciales. La verificación de elegibilidad previa usa la misma consulta de cuentas y membresías, filtrando por el identificador acordado de la cuenta candidata y sin el filtro COMPANY_ADMIN. Obtener el `user_account_id` y `person_id` de la candidata y del supervisor desde sus sesiones con `GET /api/v1/auth/me` cuando se autorice esa operación. Confirmar el UUID de Manual Acme Logistics por el slug `manual-acme` en el inventario o la URL de gestión de la empresa. El inventario se hace con un operador que ya tenga permiso de lectura sobre esos metadatos.

[P] Si falta una identidad candidata utilizable o el GLOBAL_ADMIN con step-up, detener el procedimiento. El alta inicial vincula identidades existentes y requiere una ventana separada para cualquier aprovisionamiento de identidad o recuperación. Las credenciales y autorizaciones de los dispositivos existentes quedan fuera de este flujo.

## Actualizar la demo

[D] Antes de la actualización, usar el procedimiento de respaldo del proyecto dedicado y comprobar que el archivo se puede leer con `pg_restore --list`. Guardar también el ID de la imagen pública actual para poder volver a iniciar ese binario. El siguiente procedimiento parte de Goose 24 y aplica 25 y 26.

```bash
set -euo pipefail
cd /home/ubuntu/transportation-demo
git fetch origin
git switch feature/testing-client-demo
git pull --ff-only origin feature/testing-client-demo
compose=(docker compose --env-file .env.demo -p transportation-demo -f compose.demo.yaml)
"${compose[@]}" config --quiet
umask 077
mkdir -p backups
backup="backups/pre-goose26-$(date -u +%Y%m%dT%H%M%SZ).dump"
"${compose[@]}" exec -T db sh -ceu 'PGPASSWORD="$POSTGRES_PASSWORD" exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup"
"${compose[@]}" exec -T db pg_restore --list < "$backup" > /dev/null
previous_image=$(docker inspect --format '{{.Image}}' "$("${compose[@]}" ps -q platform)")
docker image tag "$previous_image" transportation-platform:pre-goose26
"${compose[@]}" build migrate platform
before=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$before" = 24
"${compose[@]}" stop platform
"${compose[@]}" run --rm --no-deps migrate up
after=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$after" = 26
"${compose[@]}" up -d --no-deps platform
```

[D] Si la versión inicial ya es 25, comprobar 25 y aplicar únicamente el UP pendiente. La aplicación pública usa `ADMIN_HTTP_ENABLED=false`. El volumen permanece montado en el mismo proyecto. El cambio se aplica sin fixture ni bootstrap. Para revertir el binario se recupera la imagen anterior conservando Goose 26 y el registro de consumo.

## Ventana de aprovisionamiento

1. **Canal privado.** Preparar el proxy privado descrito en el procedimiento de delegación con VPN y autenticación de operador, conservando el mismo origen HTTPS, Host y RP ID. En el host de la demo, iniciar la instancia temporal en un puerto loopback libre. Autorizar sólo las rutas necesarias de sesión, WebAuthn, propuesta y concesión en el proxy privado. Verificar desde fuera que la ruta pública continúa cerrada.

   ```bash
   "${compose[@]}" run -d --no-deps --name tp-demo-first-company-admin \
     --publish 127.0.0.1:18081:8080 -e PORT=8080 -e LISTEN_HOST=0.0.0.0 \
     -e ADMIN_HTTP_ENABLED=true -e FIRST_COMPANY_ADMIN_ENABLED=true platform
   ```

2. **Preparar al revisor.** El DBA autorizado crea un login PostgreSQL exclusivo para este cambio, con expiración de 15 minutos y EXECUTE sólo sobre la confirmación. Preparar un canal TCP privado autenticado mediante SCRAM. Si la regla aplicable de pg_hba permite trust, detenerse. Usar una conexión separada a la base de la demo, con validación de su nombre y usuario efectivo antes de operar. El acceso TCP del revisor puede ir por un túnel SSH autorizado limitado al puerto PostgreSQL de la red Compose. El revisor recibe sólo sus credenciales temporales por el canal seguro.

   En psql, sustituir los 16 hexadecimales por un sufijo aleatorio nuevo, por ejemplo generado con `openssl rand -hex 8`. El DBA ejecuta:

   ```sql
   \set ON_ERROR_STOP on
   \set review_login tp_first_admin_review_0123456789abcdef
   SELECT current_database() AS demo_db \gset
   BEGIN;
   SET LOCAL password_encryption = 'scram-sha-256';
   SELECT format('CREATE ROLE %I LOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION VALID UNTIL %L',
                 :'review_login', clock_timestamp() + interval '15 minutes') \gexec
   \password :review_login
   GRANT CONNECT ON DATABASE :"demo_db" TO :"review_login";
   GRANT USAGE ON SCHEMA platform TO :"review_login";
   GRANT EXECUTE ON FUNCTION platform.confirm_first_company_admin(uuid, uuid, uuid) TO :"review_login";
   COMMIT;
   ```

   Estas sentencias asignan capacidad temporal de invocar el contrato de revisión. La asignación de negocio se escribe sólo mediante la función auditada.

3. **Primera aprobación.** El GLOBAL_ADMIN inicia sesión en el canal privado y completa `POST /api/v1/auth/webauthn/step-up/options` y `POST /api/v1/auth/webauthn/step-up/finish` con su passkey. En el mismo navegador, enviar el POST siguiente con cookies y `X-CSRF-Token` igual a `tp_csrf`. El navegador aporta el Origin HTTPS permitido:

   ```http
   POST /api/v1/admin/companies/{company_id}/first-company-admin
   Content-Type: application/json
   X-CSRF-Token: {tp_csrf}

   {"target_account_id":"{user_account_id_de_la_candidata}"}
   ```

   La respuesta 202 contiene `request_id`. Entregar al revisor ese UUID, el UUID de empresa y el UUID de cuenta por el canal de cambio. El revisor contrasta los tres con la solicitud aprobada y la identidad verificada.

4. **Segunda aprobación.** El revisor se conecta por TCP como su login temporal directamente, por ejemplo `psql -X -W -h 127.0.0.1 -p 15432 -U <review_login> -d <base_demo>` cuando usa el puerto local del túnel. Comprobar `SELECT current_database(), session_user;`. En autocommit ejecutar:

   ```sql
   \set request_id UUID_DE_SOLICITUD
   \set company_id UUID_DE_EMPRESA
   \set target_account_id UUID_DE_CUENTA
   SELECT platform.confirm_first_company_admin(
       :'request_id'::uuid, :'company_id'::uuid, :'target_account_id'::uuid
   ) AS assignment_id;
   ```

   Un UUID confirma la asignación. NULL es rechazo. Revisar la auditoría antes de repetir. Un rechazo por expiración requiere una nueva propuesta con step-up reciente y sólo es posible si el alta de esa empresa continúa sin consumirse.

5. **Concesión.** La nueva cuenta COMPANY_ADMIN inicia sesión con su contraseña existente y completa su propio step-up. Ejecuta `POST /api/v1/admin/companies/{company_id}/permission-grants` con `person_id` del supervisor, `scope_type` COMPANY, `company_id` verificado y `permission_code` `driver.manage`. Usar el mismo CSRF y Origin de su sesión. Esperar 204. El supervisor verifica 200 en Gestión de conductores de Acme, 403 para otro tenant sin permiso y registra un conductor de prueba autorizado.

6. **Auditar y cerrar.** Verificar `FIRST_COMPANY_ADMIN_PROPOSED`, `FIRST_COMPANY_ADMIN_CONFIRMED` y `permission.grant.create`. Registrar los UUID del cambio y la identidad del revisor en el expediente. Cerrar la conexión de revisión. El DBA retira únicamente el login temporal y sus ACL específicas, usando el mismo valor verificado de `review_login`:

   ```sql
   ALTER ROLE :"review_login" NOLOGIN;
   REVOKE EXECUTE ON FUNCTION platform.confirm_first_company_admin(uuid, uuid, uuid) FROM :"review_login";
   REVOKE USAGE ON SCHEMA platform FROM :"review_login";
   REVOKE CONNECT ON DATABASE :"demo_db" FROM :"review_login";
   DROP ROLE :"review_login";
   ```

   Cerrar el proxy temporal y retirar sólo el contenedor `tp-demo-first-company-admin` tras verificar que es la instancia de esa ventana. El registro de consumo y la auditoría se conservan.

## Validación local

[V] La regresión `TestAdminServicePostgres16/first_company_admin_end_to_end` inicia ahora la cuenta candidata sin passkey y exige su registro mediante `BeginRegistration`/`FinishRegistration`, con atestación sintética `none`, clave P-256 y consumo del challenge. Las firmas posteriores prueban posesión de esa clave; no prueban atestación de hardware. El proponente y el supervisor conservan sus credenciales sintéticas preexistentes.

[V] La ampliación verifica invitación del conductor creado por el supervisor, consumo único, sesión DRIVER_ACTIVATION, aprobación del enrolamiento, registro de passkey, emisión y resolución de sesión DRIVER y revocación del dispositivo. Comprueba el rechazo de una emisión pendiente con pruebas criptográficas válidas preparadas antes de revocar y de la sesión ya emitida. Es una integración de servicios de aplicación con PostgreSQL real, no una prueba de navegador ni de la frontera HTTP/CSRF.

```powershell
$env:GOTOOLCHAIN='go1.25.0'
go test ./internal/application/admin -run '^TestAdminServicePostgres16/first_company_admin_end_to_end$' -count=1 -v
```

[V] El 2026-11-19 el comando anterior terminó con PASS usando Go 1.25.0 y PostgreSQL 16 efímero: paquete `24.571s`, flujo `13.59s`, regresión de membresía `0.06s` y regresión de expiración `10.03s`. La descarga inicial de Go 1.25 requirió acceso fuera del sandbox al caché; el reintento completó la ejecución. No quedaron pruebas dirigidas en ejecución al entregar este resultado.

[V] Las regresiones `target_membership_revoked_while_waiting` y `proposer_role_expired_while_waiting` mantienen bloqueada la fila de sesión exacta del proponente y observan `pg_blocking_pids` antes de suspender la membresía candidata o esperar el vencimiento del rol según el reloj de PostgreSQL. Ambas reprodujeron una asignación indebida antes de la corrección (RED, paquete `26.042s`). Tras corregir Goose 26, ambas devuelven NULL y conservan una denegación auditada, sin asignación COMPANY_ADMIN ni consumo de la solicitud. Las concesiones inesperadas se revierten sólo dentro del harness para conservar el escenario de prueba.

[V] La confirmación bloquea primero la sesión y las filas de autorización del proponente, luego la cuenta, persona, membresía y empresa de destino. Después vuelve a evaluar elegibilidad y vencimientos con un reloj nuevo, incluyendo `valid_until` del rol proponente. Cada SELECT conserva su resultado en variables distintas; el segundo no reutiliza el valor de `FOUND` del primero. Bajo FORCE RLS, las políticas de bloqueo adicionales son exclusivas de `tp_owner`, requieren una marca local de la confirmación y usan `WITH CHECK (false)`; no conceden DML a los runtimes. No se modifican las migraciones 1–25.

[V] El harness PostgreSQL 16 efímero simula empresa activa y supervisor existente sin COMPANY_ADMIN. La prueba realiza login con Argon2id y firmas WebAuthn válidas, propuesta, confirmación con otro login SQL, autenticación y step-up del administrador asignado, grant de `driver.manage`, acceso del supervisor y alta de conductor. Comprueba RLS, falta de acceso directo del revisor, aislamiento, caducidad, confirmación concurrente, rollback y cierre tras revocar el rol. La revisión no se ha ejecutado sobre Ubuntu.

[V] La suite final `go test ./... -count=1` con Go 1.25 pasó, incluido PostgreSQL con Goose up/down/up hasta 26. Pasaron también `go vet ./...`, build Go, typecheck React, 49 pruebas frontend y build React. Compose E2E ARM64 pasó tanto en la ejecución inicial como en la repetición sobre los archivos finales, proyecto temporal `transportation-demo-e2e-244`, con roles, migraciones hasta 26, bootstrap y fixture exclusivamente sintéticos, arranque y healthcheck HTTP. El script retiró su proyecto y volumen temporales al terminar. La revisión nativa de este candidato se omitió por elección explícita del operador. El verificador independiente identificó las dos carreras posteriormente reproducidas y corregidas, pero no produjo un dictamen dinámico final.

[V] No se intervino Ubuntu ni PostgreSQL DEV persistente. El harness usa `trust` únicamente en su contenedor desechable de loopback y comprueba los permisos y el `session_user` del revisor. La autenticación SCRAM del canal de revisión debe verificarse en el entorno de destino antes de abrir la ventana. La integración utiliza autenticadores criptográficos sintéticos y no sustituye una prueba de navegador real.
