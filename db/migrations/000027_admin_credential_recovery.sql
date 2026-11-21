-- +goose Up
-- This boundary is intentionally not granted to an application role until
-- the recovered-session restrictions are installed and verified.
CREATE TABLE platform.admin_credential_recovery (
    id uuid PRIMARY KEY,
    person_id uuid NOT NULL REFERENCES platform.person(id),
    user_account_id uuid NOT NULL REFERENCES platform.user_account(id),
    normalized_identifier text NOT NULL CHECK (length(normalized_identifier) BETWEEN 3 AND 320),
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    authorization_reference text NOT NULL CHECK (length(authorization_reference) BETWEEN 1 AND 200),
    proposed_by name NOT NULL,
    approved_by name,
    status text NOT NULL CHECK (status IN ('PENDING', 'APPROVED', 'CONSUMED', 'EXPIRED')),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at),
    approved_at timestamptz,
    consumed_at timestamptz,
    CHECK (approved_by IS NULL OR approved_by <> proposed_by),
    CHECK ((status = 'PENDING' AND approved_at IS NULL AND approved_by IS NULL AND consumed_at IS NULL)
        OR (status = 'EXPIRED' AND consumed_at IS NULL AND num_nonnulls(approved_at, approved_by) IN (0,2))
        OR (status = 'APPROVED' AND approved_at IS NOT NULL AND approved_by IS NOT NULL AND consumed_at IS NULL)
        OR (status = 'CONSUMED' AND approved_at IS NOT NULL AND approved_by IS NOT NULL AND consumed_at IS NOT NULL))
);
CREATE UNIQUE INDEX admin_credential_recovery_pending_account ON platform.admin_credential_recovery(user_account_id)
    WHERE status IN ('PENDING', 'APPROVED');
ALTER TABLE platform.admin_credential_recovery OWNER TO tp_owner;
ALTER TABLE platform.admin_credential_recovery ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.admin_credential_recovery FORCE ROW LEVEL SECURITY;
CREATE POLICY admin_credential_recovery_owner ON platform.admin_credential_recovery
    TO tp_owner USING (true) WITH CHECK (true);
REVOKE ALL ON platform.admin_credential_recovery FROM PUBLIC, tp_runtime, tp_auth_runtime,
    tp_driver_auth_runtime, tp_bootstrap_runtime;

CREATE POLICY admin_recovery_person_lock ON platform.person FOR UPDATE TO tp_owner
    USING (current_setting('app.admin_recovery_lock', true) = '1') WITH CHECK (false);

-- +goose StatementBegin
CREATE FUNCTION platform.admin_recovery_operator(p_pattern text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
    SELECT EXISTS (
        SELECT 1 FROM pg_roles r WHERE r.rolname = session_user AND r.rolname ~ p_pattern
          AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolinherit)
          AND r.rolvaliduntil > clock_timestamp() AND r.rolvaliduntil <= clock_timestamp() + interval '30 minutes'
          AND NOT EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid)
    );
$$;
-- +goose StatementEnd

-- Called only inside a boundary that already holds the account advisory lock.
-- Locks protect identity and assignment against changes while checking them.
-- +goose StatementBegin
CREATE FUNCTION platform.admin_recovery_eligible(p_person uuid, p_account uuid, p_identifier text)
RETURNS boolean LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE v_until timestamptz; v_now timestamptz;
BEGIN
    PERFORM set_config('app.auth_internal', '1', true);
    PERFORM set_config('app.admin_recovery_lock', '1', true);
    PERFORM 1 FROM platform.user_account ua JOIN platform.person p ON p.id = ua.person_id
      WHERE ua.id = p_account AND p.id = p_person AND ua.status = 'ACTIVE' AND p.status = 'ACTIVE'
      FOR UPDATE OF ua, p;
    IF NOT FOUND THEN RETURN false; END IF;
    SELECT ra.valid_until INTO v_until FROM platform.role_assignment ra
      JOIN platform.role r ON r.code = ra.role_code AND r.status = 'ACTIVE'
      WHERE ra.person_id = p_person AND ra.role_code = 'GLOBAL_ADMIN' AND ra.scope_type = 'PLATFORM'
        AND ra.lifecycle_status = 'ACTIVE' AND ra.valid_from <= clock_timestamp()
        AND (ra.valid_until IS NULL OR ra.valid_until > clock_timestamp())
      LIMIT 1 FOR SHARE OF ra, r;
    IF NOT FOUND THEN RETURN false; END IF;
    v_now := clock_timestamp();
    RETURN (v_until IS NULL OR v_until > v_now)
       AND NOT EXISTS (SELECT 1 FROM platform.login_identifier WHERE user_account_id = p_account OR normalized_identifier = p_identifier)
       AND NOT EXISTS (SELECT 1 FROM platform.password_credential WHERE user_account_id = p_account)
       AND NOT EXISTS (SELECT 1 FROM platform.authenticator_credential WHERE user_account_id = p_account)
       AND NOT EXISTS (SELECT 1 FROM platform.auth_session WHERE user_account_id = p_account AND status = 'ACTIVE');
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION platform.propose_admin_recovery(p_id uuid, p_person uuid, p_account uuid, p_identifier text, p_hash bytea, p_reference text, p_seconds integer)
RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE v_now timestamptz;
BEGIN
    IF NOT platform.admin_recovery_operator('^tp_recovery_owner_[a-f0-9]{16}$') THEN
        RAISE insufficient_privilege USING MESSAGE = 'temporary platform owner login required';
    END IF;
    IF p_id IS NULL OR p_person IS NULL OR p_account IS NULL OR p_hash IS NULL OR octet_length(p_hash) <> 32
       OR p_identifier IS NULL OR p_identifier <> lower(trim(p_identifier)) OR length(p_identifier) NOT BETWEEN 3 AND 320
       OR p_reference IS NULL OR p_reference <> trim(p_reference) OR length(p_reference) NOT BETWEEN 1 AND 200
       OR p_seconds IS NULL OR p_seconds NOT BETWEEN 1 AND 600 THEN RETURN NULL; END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(p_account::text, 27001));
    IF NOT platform.admin_recovery_eligible(p_person, p_account, p_identifier) THEN RETURN NULL; END IF;
    IF NOT platform.admin_recovery_operator('^tp_recovery_owner_[a-f0-9]{16}$') THEN
        RAISE insufficient_privilege USING MESSAGE = 'temporary platform owner login expired';
    END IF;
    v_now := clock_timestamp();
    UPDATE platform.admin_credential_recovery SET status='EXPIRED'
      WHERE user_account_id=p_account AND status IN ('PENDING','APPROVED') AND expires_at <= v_now;
    IF EXISTS (SELECT 1 FROM platform.admin_credential_recovery WHERE user_account_id=p_account AND status IN ('PENDING','APPROVED')) THEN RETURN NULL; END IF;
    INSERT INTO platform.admin_credential_recovery(id,person_id,user_account_id,normalized_identifier,token_hash,authorization_reference,proposed_by,status,created_at,expires_at)
      VALUES(p_id,p_person,p_account,p_identifier,p_hash,p_reference,session_user,'PENDING',v_now,v_now+make_interval(secs=>p_seconds));
    INSERT INTO platform.security_audit_event(id,event_type,outcome,subject_user_account_id,details)
      VALUES(gen_random_uuid(),'ADMIN_RECOVERY_PROPOSED','SUCCESS',p_account,jsonb_build_object('request_id',p_id,'operator',session_user,'reference',p_reference));
    RETURN p_id;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION platform.confirm_admin_recovery(p_id uuid, p_person uuid, p_account uuid, p_reference text)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE r platform.admin_credential_recovery%ROWTYPE; v_now timestamptz;
BEGIN
    IF NOT platform.admin_recovery_operator('^tp_recovery_review_[a-f0-9]{16}$') THEN
        RAISE insufficient_privilege USING MESSAGE = 'temporary independent reviewer login required';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(p_account::text, 27001));
    SELECT * INTO r FROM platform.admin_credential_recovery WHERE id=p_id FOR UPDATE;
    IF NOT FOUND OR r.person_id IS DISTINCT FROM p_person OR r.user_account_id IS DISTINCT FROM p_account
       OR r.authorization_reference IS DISTINCT FROM p_reference OR r.proposed_by=session_user OR r.status <> 'PENDING' THEN RETURN false; END IF;
    IF NOT platform.admin_recovery_eligible(p_person,p_account,r.normalized_identifier) THEN RETURN false; END IF;
    v_now := clock_timestamp();
    IF r.expires_at <= v_now OR NOT platform.admin_recovery_operator('^tp_recovery_review_[a-f0-9]{16}$') THEN RETURN false; END IF;
    UPDATE platform.admin_credential_recovery SET status='APPROVED',approved_by=session_user,approved_at=v_now WHERE id=p_id;
    INSERT INTO platform.security_audit_event(id,event_type,outcome,subject_user_account_id,details)
      VALUES(gen_random_uuid(),'ADMIN_RECOVERY_APPROVED','SUCCESS',p_account,jsonb_build_object('request_id',p_id,'reviewer',session_user,'reference',p_reference));
    RETURN true;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION platform.consume_admin_recovery(p_hash bytea, p_password_hash text, p_parameters jsonb, p_credential uuid)
RETURNS TABLE(user_account_id uuid, person_id uuid) LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE r platform.admin_credential_recovery%ROWTYPE; v_now timestamptz;
BEGIN
    IF NOT platform.admin_recovery_operator('^tp_recovery_app_[a-f0-9]{16}$') THEN RAISE EXCEPTION 'invalid recovery operator' USING ERRCODE='42501'; END IF;
    IF p_hash IS NULL OR octet_length(p_hash) <> 32 OR p_password_hash IS NULL OR p_password_hash NOT LIKE 'argon2id$%'
       OR p_parameters IS NULL OR jsonb_typeof(p_parameters) <> 'object' OR p_credential IS NULL THEN RETURN; END IF;
    SELECT * INTO r FROM platform.admin_credential_recovery WHERE token_hash=p_hash;
    IF NOT FOUND THEN RETURN; END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(r.user_account_id::text, 27001));
    SELECT * INTO r FROM platform.admin_credential_recovery WHERE token_hash=p_hash FOR UPDATE;
    IF NOT FOUND OR r.status <> 'APPROVED' THEN RETURN; END IF;
    IF NOT platform.admin_recovery_eligible(r.person_id,r.user_account_id,r.normalized_identifier) THEN RETURN; END IF;
    v_now := clock_timestamp();
    IF r.expires_at <= v_now OR NOT platform.admin_recovery_operator('^tp_recovery_app_[a-f0-9]{16}$') THEN RETURN; END IF;
    INSERT INTO platform.login_identifier(id,user_account_id,normalized_identifier) VALUES(gen_random_uuid(),r.user_account_id,r.normalized_identifier);
    IF r.expires_at <= clock_timestamp() THEN RAISE EXCEPTION 'recovery authorization expired' USING ERRCODE='42501'; END IF;
    INSERT INTO platform.password_credential(id,user_account_id,purpose,password_hash,kdf_name,kdf_parameters)
      VALUES(p_credential,r.user_account_id,'LOGIN',p_password_hash,'argon2id',p_parameters);
    v_now := clock_timestamp();
    IF r.expires_at <= v_now THEN RAISE EXCEPTION 'recovery authorization expired' USING ERRCODE='42501'; END IF;
    UPDATE platform.admin_credential_recovery SET status='CONSUMED',consumed_at=v_now WHERE id=r.id;
    INSERT INTO platform.security_audit_event(id,event_type,outcome,subject_user_account_id,details)
      VALUES(gen_random_uuid(),'ADMIN_RECOVERY_CONSUMED','SUCCESS',r.user_account_id,jsonb_build_object('request_id',r.id));
    IF r.expires_at <= clock_timestamp() OR NOT platform.admin_recovery_operator('^tp_recovery_app_[a-f0-9]{16}$') THEN RAISE EXCEPTION 'recovery authorization or operator expired' USING ERRCODE='42501'; END IF;
    RETURN QUERY SELECT r.user_account_id,r.person_id;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION platform.admin_recovery_session_allowed(p_hash bytea)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE v_session uuid; v_account uuid; v_person uuid;
BEGIN
    IF p_hash IS NULL OR octet_length(p_hash) <> 32 THEN RETURN false; END IF;
    SELECT s.id,ua.id,p.id INTO v_session,v_account,v_person
      FROM platform.auth_session s JOIN platform.user_account ua ON ua.id=s.user_account_id
      JOIN platform.person p ON p.id=ua.person_id
     WHERE s.token_hash=p_hash AND s.status='ACTIVE' AND ua.status='ACTIVE' AND p.status='ACTIVE'
       AND s.session_epoch=ua.session_epoch AND s.idle_expires_at>clock_timestamp() AND s.absolute_expires_at>clock_timestamp();
    IF NOT FOUND THEN RETURN false; END IF;
    IF NOT EXISTS (SELECT 1 FROM platform.admin_credential_recovery WHERE user_account_id=v_account AND status='CONSUMED') THEN
        RETURN true;
    END IF;
    RETURN coalesce(platform.verify_driver_manage_step_up(p_hash,v_session,v_account,v_person),false);
END;
$$;
-- +goose StatementEnd

-- The runtime transaction binds the proof to its server-derived principal.
-- For a recovered account the delegated step-up function takes share locks on
-- the session, account and credential until the caller's transaction ends.
-- +goose StatementBegin
CREATE FUNCTION platform.admin_recovery_authorize(p_hash bytea,p_session uuid,p_account uuid,p_person uuid)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM platform.auth_session s JOIN platform.user_account u ON u.id=s.user_account_id
        WHERE s.token_hash=p_hash AND s.id=p_session AND u.id=p_account AND u.person_id=p_person) THEN
        RETURN false;
    END IF;
    RETURN platform.admin_recovery_session_allowed(p_hash);
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION platform.admin_recovery_operator(text) OWNER TO tp_owner;
ALTER FUNCTION platform.admin_recovery_eligible(uuid,uuid,text) OWNER TO tp_owner;
ALTER FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer) OWNER TO tp_owner;
ALTER FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text) OWNER TO tp_owner;
ALTER FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid) OWNER TO tp_owner;
ALTER FUNCTION platform.admin_recovery_session_allowed(bytea) OWNER TO tp_owner;
ALTER FUNCTION platform.admin_recovery_authorize(bytea,uuid,uuid,uuid) OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.admin_recovery_operator(text), platform.admin_recovery_eligible(uuid,uuid,text),
    platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer), platform.confirm_admin_recovery(uuid,uuid,uuid,text),
    platform.consume_admin_recovery(bytea,text,jsonb,uuid) FROM PUBLIC, tp_runtime, tp_auth_runtime, tp_driver_auth_runtime, tp_bootstrap_runtime;
REVOKE ALL ON FUNCTION platform.admin_recovery_session_allowed(bytea) FROM PUBLIC, tp_runtime, tp_auth_runtime, tp_driver_auth_runtime, tp_bootstrap_runtime;
GRANT EXECUTE ON FUNCTION platform.admin_recovery_session_allowed(bytea) TO tp_auth_runtime;
REVOKE ALL ON FUNCTION platform.admin_recovery_authorize(bytea,uuid,uuid,uuid) FROM PUBLIC, tp_runtime, tp_auth_runtime, tp_driver_auth_runtime, tp_bootstrap_runtime;
GRANT EXECUTE ON FUNCTION platform.admin_recovery_authorize(bytea,uuid,uuid,uuid) TO tp_runtime;

-- +goose Down
DROP FUNCTION platform.admin_recovery_authorize(bytea,uuid,uuid,uuid);
DROP FUNCTION platform.admin_recovery_session_allowed(bytea);
DROP FUNCTION platform.consume_admin_recovery(bytea,text,jsonb,uuid);
DROP FUNCTION platform.confirm_admin_recovery(uuid,uuid,uuid,text);
DROP FUNCTION platform.propose_admin_recovery(uuid,uuid,uuid,text,bytea,text,integer);
DROP FUNCTION platform.admin_recovery_eligible(uuid,uuid,text);
DROP FUNCTION platform.admin_recovery_operator(text);
DROP POLICY admin_recovery_person_lock ON platform.person;
DROP TABLE platform.admin_credential_recovery;
