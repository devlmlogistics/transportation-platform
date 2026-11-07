# Delegación de driver.manage

[V] La concesión usa `POST /api/v1/admin/companies/{company_id}/permission-grants`. El código sólo abre una excepción para `driver.manage` de alcance COMPANY. La lista de otros permisos delegables conserva su política.

[V] Se exige actor distinto del destinatario, cuenta y persona activas, membresías empresariales vigentes, rol COMPANY_ADMIN vigente en la empresa solicitada y permiso efectivo `permission.grant.manage` en esa empresa. La empresa de la URL se usa para RLS y auditoría. Una discrepancia con el payload o un alcance PLATFORM u OPERATION produce 403. La concesión se evalúa dentro de la transacción y bloquea las membresías, las asignaciones relevantes y la sesión y credencial que respaldan el step-up.

[V] Goose 000025 agrega una función booleana SECURITY DEFINER con `search_path` fijo y EXECUTE para `tp_runtime`. Comprueba en PostgreSQL la sesión administrativa exacta, su hash derivado de la cookie, cuenta, persona, epoch, plazos y credencial de step-up activa de esa cuenta. El cliente no provee el nivel de seguridad. La migración conserva RLS/FORCE RLS, los datos y las concesiones existentes.

[V] El grant exitoso y `permission.grant.create` son atómicos. El evento registra el UUID del grant, actor, empresa y destinatario, además de `permission_code`. Las denegaciones de la política se registran después del rollback en `admin_denied_attempt` con actor, empresa solicitada, destinatario, permiso y motivo. Los rechazos previos de autenticación, Origin o CSRF se procesan en la frontera HTTP. El evento de delegación no contiene material de autenticación.

## Inventario de sólo lectura

[P] La existencia de un operador apto en Ubuntu requiere verificación del responsable de la demo. Ejecutar esta consulta con una conexión existente autorizada a leer metadatos de identidad, credenciales y permisos de la empresa. Comprobar antes `current_database()` y el rol de conexión. La consulta devuelve metadatos y booleanos. La ausencia de resultados bajo un rol filtrado por RLS requiere contrastar con el inventario autorizado.

```sql
BEGIN READ ONLY;
WITH scope AS (
    SELECT id, legal_name FROM platform.company
    WHERE slug = 'manual-acme' AND status = 'ACTIVE'
)
SELECT c.id AS company_id, c.legal_name, p.id AS person_id,
       u.id AS user_account_id, li.normalized_identifier,
       (
           EXISTS (
               SELECT 1 FROM platform.role_permission rp
               JOIN platform.role_assignment a ON a.role_code = rp.role_code
               JOIN platform.role r ON r.code = a.role_code AND r.status = 'ACTIVE'
               WHERE rp.permission_code = 'permission.grant.manage'
                 AND a.person_id = p.id AND a.company_id = c.id
                 AND a.scope_type = 'COMPANY' AND a.lifecycle_status = 'ACTIVE'
                 AND a.valid_from <= now() AND (a.valid_until IS NULL OR a.valid_until > now())
           ) OR EXISTS (
               SELECT 1 FROM platform.permission_grant g
               WHERE g.permission_code = 'permission.grant.manage'
                 AND g.person_id = p.id AND g.company_id = c.id
                 AND g.scope_type = 'COMPANY' AND g.lifecycle_status = 'ACTIVE'
                 AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
           )
       ) AND EXISTS (
           SELECT 1 FROM platform.permission pp JOIN platform.permission_scope ps ON ps.permission_code = pp.code
           WHERE pp.code = 'permission.grant.manage' AND pp.status = 'ACTIVE' AND ps.scope_type = 'COMPANY'
       ) AS grant_authority,
       EXISTS (
           SELECT 1 FROM platform.password_credential pc
           WHERE pc.user_account_id = u.id AND pc.purpose = 'LOGIN' AND pc.status = 'ACTIVE'
             AND (pc.expires_at IS NULL OR pc.expires_at > now())
       ) AS can_attempt_admin_login,
       EXISTS (
           SELECT 1 FROM platform.authenticator_credential ac
           WHERE ac.user_account_id = u.id AND ac.status = 'ACTIVE'
       ) AS has_active_passkey
FROM scope c
JOIN platform.company_membership cm ON cm.company_id = c.id AND cm.status = 'ACTIVE'
JOIN platform.person p ON p.id = cm.person_id AND p.status = 'ACTIVE'
JOIN platform.user_account u ON u.person_id = p.id AND u.status = 'ACTIVE'
LEFT JOIN platform.login_identifier li ON li.user_account_id = u.id AND li.status = 'ACTIVE'
WHERE cm.valid_from <= now() AND (cm.valid_until IS NULL OR cm.valid_until > now())
  AND EXISTS (
      SELECT 1 FROM platform.role_assignment a
      JOIN platform.role r ON r.code = a.role_code AND r.status = 'ACTIVE'
      WHERE a.person_id = p.id AND a.company_id = c.id
        AND a.role_code = 'COMPANY_ADMIN' AND a.scope_type = 'COMPANY'
        AND a.lifecycle_status = 'ACTIVE' AND a.valid_from <= now()
        AND (a.valid_until IS NULL OR a.valid_until > now())
  );
ROLLBACK;
```

[V] La fila debe corresponder a una cuenta diferente del supervisor, tener identificador activo y las tres condiciones verdaderas. La presencia de una passkey activa sólo acredita su estado en el inventario. Su posesión y funcionamiento se comprueban con la ceremonia WebAuthn posterior. Login, step-up y el GET autenticado pueden generar escrituras de sesión o auditoría y quedan para la ventana autorizada.

[P] Si existe un COMPANY_ADMIN elegible con login pero carece de passkey, enrolar su propia credencial mediante la ceremonia administrativa existente en la ventana aprobada. Si falta un COMPANY_ADMIN con autoridad, la delegación queda bloqueada. El endpoint actual sólo delega roles empresariales de menor privilegio y el rol GLOBAL_ADMIN por sí solo carece de autoridad COMPANY para esta concesión.

[D] Para ese último caso, diseñar un aprovisionamiento inicial aparte, de un solo uso y con doble aprobación, que valide identidad, consentimiento y membresía de un candidato existente. La operación debe exigir una sesión PLATFORM con step-up y una autorización independiente vinculada a empresa, persona y rol COMPANY_ADMIN, registrar ambas aprobaciones y asignar el rol dentro de una transacción auditada. Su revisión, implementación y ejecución requieren autorización separada.

## Canal privado y actualización desde Goose 24

[D] Mantener la instancia pública con `ADMIN_HTTP_ENABLED=false`. Para operar, usar una instancia temporal del mismo build en la red de la demo, accesible exclusivamente desde un proxy privado para operadores mediante VPN y autenticación del proxy. Limitar el proxy a login, sesión, WebAuthn y a la ruta de concesión y lecturas de verificación necesarias. Restringir el acceso directo al puerto Go al proxy. El operador accede al mismo hostname HTTPS por DNS privado con certificado válido, preservando Host, Origin y RP ID. Los controles de sesión, COMPANY, CSRF y step-up se aplican igualmente en el canal privado.

[P] Antes de encender el canal, verificar desde una red pública que la ruta de administración permanece cerrada y que el puerto privado no es alcanzable. Verificar desde el canal privado que las peticiones sin sesión y sin CSRF válido son rechazadas. La configuración del proxy privado se adapta al despliegue autorizado y queda fuera de este cambio. Cerrar el canal temporal al terminar la operación.

[D] Con respaldo e imagen anterior conservados, actualizar el código desde `feature/testing-client-demo` y ejecutar en el proyecto existente:

```bash
set -euo pipefail
cd /home/ubuntu/transportation-demo
git fetch origin
git switch feature/testing-client-demo
git pull --ff-only origin feature/testing-client-demo
compose=(docker compose --env-file .env.demo -p transportation-demo -f compose.demo.yaml)
"${compose[@]}" config --quiet
"${compose[@]}" build migrate platform
before=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$before" = 24
"${compose[@]}" stop platform
"${compose[@]}" run --rm --no-deps migrate up
after=$("${compose[@]}" run --rm --no-deps migrate version | tail -n 1 | tr -d '\r')
test "$after" = 25
"${compose[@]}" up -d --no-deps platform
```

[D] Aplicar sólo Goose UP. Para revertir la aplicación se puede recuperar la imagen anterior con la API pública cerrada y mantener el esquema aditivo en 25. El fixture y bootstrap quedan excluidos de la actualización.

## Operación y comprobación

1. Obtener el `person_id` del supervisor con `GET /api/v1/auth/me` en su sesión. Confirmar el `company_id` con el inventario anterior o con la URL que solicita la consola y comprobar la membresía vía `GET /api/v1/admin/companies/{company_id}/memberships` en el canal privado.
2. Iniciar sesión como operador en un perfil separado. En el mismo origen HTTPS y con esa misma cookie, hacer POST a `/api/v1/auth/webauthn/step-up/options`, completar `navigator.credentials.get` y enviar `challenge_id` y `credential` a POST `/api/v1/auth/webauthn/step-up/finish`. Usar el helper `completeStepUp` del frontend si se incorpora a la consola privada. Confirmar `WEBAUTHN_STEP_UP` y proceder antes de `expires_at`.
3. Desde la sesión del operador, enviar POST a `/api/v1/admin/companies/{company_id}/permission-grants`. El navegador aporta `Origin` y la cookie de sesión. Enviar `Content-Type: application/json` y `X-CSRF-Token` con el valor de `tp_csrf`. Omitir `Idempotency-Key`, que esta API rechaza.

   ```json
   {
     "person_id": "{person_id_del_supervisor}",
     "company_id": "{company_id_verificado}",
     "scope_type": "COMPANY",
     "permission_code": "driver.manage"
   }
   ```

4. Esperar 204 y verificar `permission.grant.create` en `GET /api/v1/admin/companies/{company_id}/audit-events` con `audit.read`. Revisar destinatario, permiso y actor. Un intento concurrente duplicado devuelve 409. Una denegación deja su motivo en el registro de seguridad.
5. Con el supervisor, verificar 200 en `GET /api/v1/supervisor/drivers?company_id={acme}` y 403 sin datos con el UUID verificado de otra empresa donde no tenga ese permiso. Confirmar que el panel habilita «Registrar conductor».

## Pruebas

[V] La suite administrativa usa el harness PostgreSQL 16 efímero. Cubre paso permitido, sesión sin step-up, paso vencido, hash de otra sesión, credencial revocada, falta de permiso o rol, cruces de empresa y scope, autoasignación y suspensión, permisos restantes, auditoría de éxito y denegación, privilegios, RLS, concurrencia y rollback ante un fallo forzado de auditoría. La suite Go de persistencia incluye Goose up/down/up hasta 25. No se usaron datos del entorno desplegado.

[V] El 2026-11-07 pasaron `go test ./... -count=1`, `go vet ./...`, el build Go y el build local de la imagen Docker con compilación React y TypeScript. No hubo cambios React. El canal privado descrito y la ceremonia con el operador de Ubuntu quedan pendientes de verificación operativa.
