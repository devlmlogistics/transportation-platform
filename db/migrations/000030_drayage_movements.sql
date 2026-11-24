-- +goose Up
INSERT INTO platform.permission(code, resource, action, description)
VALUES ('drayage.movement.own', 'drayage.movement', 'own', 'Create and read own movements.');
INSERT INTO platform.permission_scope VALUES ('drayage.movement.own', 'OPERATION');
INSERT INTO platform.role_permission VALUES ('DRIVER', 'drayage.movement.own');

CREATE TABLE platform.drayage_movement (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    company_id uuid NOT NULL,
    company_operation_id uuid NOT NULL,
    person_id uuid NOT NULL,
    idempotency_key uuid NOT NULL,
    movement_type text NOT NULL CHECK (movement_type IN ('PORT_TO_YARD_FULL','YARD_TO_PORT_EMPTY','YARD_TO_PORT_NO_CONTAINER')),
    container_number text NOT NULL DEFAULT '',
    observations text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'RECORDED' CHECK (status = 'RECORDED'),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (company_id,company_operation_id) REFERENCES platform.company_operation(company_id,id),
    FOREIGN KEY (company_id,person_id) REFERENCES platform.company_membership(company_id,person_id),
    UNIQUE (company_id,company_operation_id,person_id,idempotency_key),
    CHECK (length(container_number) <= 64 AND length(observations) <= 2000),
    CHECK ((movement_type = 'YARD_TO_PORT_NO_CONTAINER' AND container_number = '') OR
           (movement_type <> 'YARD_TO_PORT_NO_CONTAINER' AND length(btrim(container_number)) > 0))
);
CREATE TABLE platform.drayage_movement_audit (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    movement_id uuid NOT NULL REFERENCES platform.drayage_movement(id),
    actor_user_account_id uuid NOT NULL REFERENCES platform.user_account(id),
    event_type text NOT NULL CHECK (event_type = 'MOVEMENT_RECORDED'),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
ALTER TABLE platform.drayage_movement OWNER TO tp_owner;
ALTER TABLE platform.drayage_movement_audit OWNER TO tp_owner;
ALTER TABLE platform.drayage_movement ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.drayage_movement FORCE ROW LEVEL SECURITY;
ALTER TABLE platform.drayage_movement_audit ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.drayage_movement_audit FORCE ROW LEVEL SECURITY;
CREATE POLICY drayage_owner ON platform.drayage_movement TO tp_owner USING (true) WITH CHECK (true);
CREATE POLICY drayage_audit_owner ON platform.drayage_movement_audit TO tp_owner USING (true) WITH CHECK (true);
REVOKE ALL ON platform.drayage_movement, platform.drayage_movement_audit FROM PUBLIC, tp_runtime, tp_auth_runtime, tp_driver_auth_runtime;

-- +goose StatementBegin
CREATE FUNCTION platform.drayage_movements(p_token_hash bytea,p_action text,p_key uuid,p_type text,p_container text,p_observations text)
RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,platform AS $$
DECLARE s record; m platform.drayage_movement%ROWTYPE; v_now timestamptz:=clock_timestamp(); v_rows integer;
BEGIN
 PERFORM set_config('app.device_boundary','device-admin-v1',true);
 SELECT * INTO s FROM platform.resolve_auth_session_http(p_token_hash);
 IF NOT FOUND OR s.session_policy <> 'DRIVER' OR s.active_company_id IS NULL OR s.active_operation_id IS NULL THEN
   RETURN jsonb_build_object('status','FORBIDDEN');
 END IF;
 IF NOT EXISTS (SELECT 1 FROM platform.device_authorization da WHERE da.id=s.device_authorization_id
      AND da.user_account_id=s.user_account_id AND da.company_id=s.active_company_id
      AND da.company_operation_id=s.active_operation_id AND da.status='ACTIVE' AND (da.expires_at IS NULL OR da.expires_at>v_now))
    OR NOT platform.device_scope_membership_active(s.person_id,s.active_company_id,s.active_operation_id,v_now)
    OR NOT EXISTS (SELECT 1 FROM platform.company_operation co WHERE co.company_id=s.active_company_id AND co.id=s.active_operation_id AND co.operation_type_code='DRAYAGE' AND co.status='ACTIVE')
    OR NOT platform.device_admin_scope_allowed(s.person_id,s.active_company_id,s.active_operation_id,'drayage.movement.own',v_now) THEN
   RETURN jsonb_build_object('status','FORBIDDEN');
 END IF;
 IF p_action='list' THEN
   RETURN jsonb_build_object('status','OK','movements',COALESCE((SELECT jsonb_agg(to_jsonb(q) ORDER BY q.recorded_at DESC,q.id DESC) FROM
     (SELECT id,movement_type,container_number,observations,status,recorded_at,idempotency_key FROM platform.drayage_movement
      WHERE company_id=s.active_company_id AND company_operation_id=s.active_operation_id AND person_id=s.person_id ORDER BY recorded_at DESC,id DESC) q),'[]'::jsonb));
 END IF;
 IF p_action<>'create' OR p_key IS NULL OR p_type NOT IN ('PORT_TO_YARD_FULL','YARD_TO_PORT_EMPTY','YARD_TO_PORT_NO_CONTAINER')
    OR p_container IS NULL OR p_observations IS NULL OR length(p_container)>64 OR length(p_observations)>2000
    OR (p_type='YARD_TO_PORT_NO_CONTAINER' AND p_container<>'') OR (p_type<>'YARD_TO_PORT_NO_CONTAINER' AND length(btrim(p_container))=0) THEN
   RETURN jsonb_build_object('status','INVALID');
 END IF;
 INSERT INTO platform.drayage_movement(company_id,company_operation_id,person_id,idempotency_key,movement_type,container_number,observations)
 VALUES(s.active_company_id,s.active_operation_id,s.person_id,p_key,p_type,p_container,p_observations)
 ON CONFLICT (company_id,company_operation_id,person_id,idempotency_key) DO NOTHING;
 GET DIAGNOSTICS v_rows = ROW_COUNT;
 SELECT * INTO m FROM platform.drayage_movement WHERE company_id=s.active_company_id AND company_operation_id=s.active_operation_id AND person_id=s.person_id AND idempotency_key=p_key;
 IF m.movement_type<>p_type OR m.container_number<>p_container OR m.observations<>p_observations THEN RETURN jsonb_build_object('status','CONFLICT'); END IF;
 IF v_rows=1 THEN
   INSERT INTO platform.drayage_movement_audit(movement_id,actor_user_account_id,event_type) VALUES(m.id,s.user_account_id,'MOVEMENT_RECORDED');
 END IF;
 RETURN jsonb_build_object('status',CASE WHEN v_rows=1 THEN 'CREATED' ELSE 'OK' END,'movement',to_jsonb(m)-'person_id'-'company_id'-'company_operation_id');
END $$;
-- +goose StatementEnd
ALTER FUNCTION platform.drayage_movements(bytea,text,uuid,text,text,text) OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.drayage_movements(bytea,text,uuid,text,text,text) FROM PUBLIC, tp_auth_runtime, tp_driver_auth_runtime;
GRANT EXECUTE ON FUNCTION platform.drayage_movements(bytea,text,uuid,text,text,text) TO tp_runtime;

-- +goose Down
DROP FUNCTION platform.drayage_movements(bytea,text,uuid,text,text,text);
DROP TABLE platform.drayage_movement_audit;
DROP TABLE platform.drayage_movement;
DELETE FROM platform.role_permission WHERE role_code='DRIVER' AND permission_code='drayage.movement.own';
DELETE FROM platform.permission_scope WHERE permission_code='drayage.movement.own';
DELETE FROM platform.permission WHERE code='drayage.movement.own';
