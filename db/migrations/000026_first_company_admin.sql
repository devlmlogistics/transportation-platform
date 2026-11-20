-- +goose Up
CREATE TABLE platform.first_company_admin_request (
    id uuid PRIMARY KEY,
    company_id uuid NOT NULL REFERENCES platform.company(id),
    target_account_id uuid NOT NULL REFERENCES platform.user_account(id),
    proposed_by uuid NOT NULL REFERENCES platform.user_account(id),
    proposal_session_id uuid NOT NULL REFERENCES platform.auth_session(id),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at),
    approved_at timestamptz,
    approved_by name,
    assignment_id uuid REFERENCES platform.role_assignment(id),
    CHECK (proposed_by <> target_account_id),
    CHECK (num_nonnulls(approved_at, approved_by, assignment_id) IN (0, 3))
);
CREATE UNIQUE INDEX first_company_admin_once ON platform.first_company_admin_request(company_id)
    WHERE assignment_id IS NOT NULL;
CREATE UNIQUE INDEX first_company_admin_review_once ON platform.first_company_admin_request(approved_by)
    WHERE approved_by IS NOT NULL;
CREATE INDEX first_company_admin_pending ON platform.first_company_admin_request(company_id, expires_at);
ALTER TABLE platform.first_company_admin_request OWNER TO tp_owner;
ALTER TABLE platform.first_company_admin_request ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.first_company_admin_request FORCE ROW LEVEL SECURITY;
CREATE POLICY first_company_admin_owner ON platform.first_company_admin_request
    TO tp_owner USING (true) WITH CHECK (true);
REVOKE ALL ON platform.first_company_admin_request FROM PUBLIC, tp_runtime, tp_auth_runtime,
    tp_driver_auth_runtime, tp_bootstrap_runtime;

-- PostgreSQL row locks also require an UPDATE USING policy under FORCE RLS.
-- These owner-only policies admit locks inside the confirmation boundary but
-- deliberately reject updated rows; they grant no runtime table privileges.
CREATE POLICY first_company_admin_person_lock ON platform.person FOR UPDATE TO tp_owner
    USING (current_setting('app.first_company_admin_lock', true) = '1') WITH CHECK (false);
CREATE POLICY first_company_admin_membership_lock ON platform.company_membership FOR UPDATE TO tp_owner
    USING (current_setting('app.first_company_admin_lock', true) = '1') WITH CHECK (false);
CREATE POLICY first_company_admin_company_lock ON platform.company FOR UPDATE TO tp_owner
    USING (current_setting('app.first_company_admin_lock', true) = '1') WITH CHECK (false);

-- Internal eligibility checks. Called under the company advisory lock and
-- with the authentication owner marker set by the two entry points.
-- +goose StatementBegin
CREATE FUNCTION platform.first_company_admin_target(p_company uuid, p_account uuid, p_at timestamptz)
RETURNS uuid LANGUAGE sql STABLE SET search_path = pg_catalog, platform AS $$
    SELECT ua.person_id
      FROM platform.user_account ua
      JOIN platform.person p ON p.id = ua.person_id AND p.status = 'ACTIVE'
     WHERE ua.id = p_account AND ua.status = 'ACTIVE'
       AND EXISTS (SELECT 1 FROM platform.role WHERE code = 'COMPANY_ADMIN' AND status = 'ACTIVE')
       AND platform.device_scope_membership_active(p.id, p_company, NULL, p_at)
       AND EXISTS (
           SELECT 1 FROM platform.login_identifier li
           WHERE li.user_account_id = ua.id AND li.status = 'ACTIVE'
       )
       AND EXISTS (
           SELECT 1 FROM platform.password_credential pc
           WHERE pc.user_account_id = ua.id AND pc.purpose = 'LOGIN' AND pc.status = 'ACTIVE'
             AND (pc.expires_at IS NULL OR pc.expires_at > p_at)
       )
       AND EXISTS (
           SELECT 1 FROM platform.authenticator_credential ac
           WHERE ac.user_account_id = ua.id AND ac.status = 'ACTIVE'
       )
       AND NOT EXISTS (
           SELECT 1 FROM platform.role_assignment ra
           JOIN platform.user_account existing ON existing.person_id = ra.person_id AND existing.status = 'ACTIVE'
           JOIN platform.person ep ON ep.id = existing.person_id AND ep.status = 'ACTIVE'
           WHERE ra.company_id = p_company AND ra.scope_type = 'COMPANY'
             AND ra.role_code = 'COMPANY_ADMIN' AND ra.lifecycle_status = 'ACTIVE'
             AND ra.valid_from <= p_at AND (ra.valid_until IS NULL OR ra.valid_until > p_at)
             AND platform.device_scope_membership_active(ep.id, p_company, NULL, p_at)
       );
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION platform.propose_first_company_admin(
    p_hash bytea, p_session uuid, p_actor uuid, p_person uuid,
    p_company uuid, p_target uuid
) RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE
    v_now timestamptz;
    v_id uuid;
    v_expiry timestamptz;
BEGIN
    PERFORM set_config('app.auth_internal', '1', true);
    PERFORM set_config('app.device_boundary', 'device-admin-v1', true);
    IF p_company IS NULL OR p_target IS NULL OR p_target = p_actor THEN
        RETURN NULL;
    END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(p_company::text, 26026));
    IF NOT coalesce(platform.verify_driver_manage_step_up(p_hash, p_session, p_actor, p_person), false) THEN
        RETURN NULL;
    END IF;
    v_now := clock_timestamp();
    SELECT least(s.step_up_expires_at, s.idle_expires_at, s.absolute_expires_at, v_now + interval '5 minutes')
      INTO v_expiry FROM platform.auth_session s WHERE s.id = p_session;
    IF v_expiry <= v_now OR NOT EXISTS (
        SELECT 1 FROM platform.role_assignment ra JOIN platform.role r ON r.code = ra.role_code AND r.status = 'ACTIVE'
        WHERE ra.person_id = p_person AND ra.scope_type = 'PLATFORM' AND ra.role_code = 'GLOBAL_ADMIN'
          AND ra.lifecycle_status = 'ACTIVE' AND ra.valid_from <= v_now
          AND (ra.valid_until IS NULL OR ra.valid_until > v_now)
    ) THEN
        RETURN NULL;
    END IF;
    IF EXISTS (SELECT 1 FROM platform.first_company_admin_request WHERE company_id = p_company AND assignment_id IS NOT NULL)
       OR platform.first_company_admin_target(p_company, p_target, v_now) IS NULL THEN
        INSERT INTO platform.security_audit_event(id,event_type,outcome,actor_user_account_id,reason_code,details)
        VALUES (gen_random_uuid(),'FIRST_COMPANY_ADMIN_PROPOSED','DENIED',p_actor,'INELIGIBLE',
                jsonb_build_object('requested_company_id',p_company,'requested_account_id',p_target));
        RETURN NULL;
    END IF;
    SELECT id INTO v_id FROM platform.first_company_admin_request
    WHERE company_id = p_company AND expires_at > v_now AND assignment_id IS NULL
      AND proposed_by = p_actor AND proposal_session_id = p_session AND target_account_id = p_target;
    IF FOUND THEN RETURN v_id; END IF;
    v_id := gen_random_uuid();
    INSERT INTO platform.first_company_admin_request
        (id,company_id,target_account_id,proposed_by,proposal_session_id,created_at,expires_at)
    VALUES (v_id,p_company,p_target,p_actor,p_session,v_now,v_expiry);
    INSERT INTO platform.security_audit_event
        (id,event_type,outcome,actor_user_account_id,subject_user_account_id,company_id,details)
    VALUES (gen_random_uuid(),'FIRST_COMPANY_ADMIN_PROPOSED','SUCCESS',p_actor,p_target,p_company,
            jsonb_build_object('request_id',v_id));
    RETURN v_id;
END;
$$;
-- +goose StatementEnd

-- The reviewer authenticates directly to PostgreSQL using a separately
-- controlled, expiring login with an explicit EXECUTE grant and no table DML.
-- +goose StatementBegin
CREATE FUNCTION platform.confirm_first_company_admin(p_request uuid, p_company uuid, p_target uuid)
RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
DECLARE
    v_request platform.first_company_admin_request%ROWTYPE;
    v_person uuid;
    v_assignment uuid;
    v_now timestamptz;
    v_review_expires_at timestamptz;
    v_proposer_expires_at timestamptz;
BEGIN
    SELECT r.rolvaliduntil INTO v_review_expires_at FROM pg_roles r WHERE r.rolname = session_user
          AND r.rolname ~ '^tp_first_admin_review_[a-f0-9]{16}$'
          AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolinherit)
          AND r.rolvaliduntil > clock_timestamp() AND r.rolvaliduntil <= clock_timestamp() + interval '30 minutes'
          AND NOT EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid);
    IF NOT FOUND THEN
        RAISE insufficient_privilege USING MESSAGE = 'independent review login required';
    END IF;
    PERFORM set_config('app.auth_internal', '1', true);
    PERFORM set_config('app.device_boundary', 'device-admin-v1', true);
    PERFORM set_config('app.first_company_admin_lock', '1', true);
    PERFORM pg_advisory_xact_lock(hashtextextended(session_user::text, 26027));
    PERFORM pg_advisory_xact_lock(hashtextextended(p_company::text, 26026));
    SELECT * INTO v_request FROM platform.first_company_admin_request
      WHERE id = p_request AND company_id = p_company AND target_account_id = p_target FOR UPDATE;
    IF v_review_expires_at <= clock_timestamp() THEN
        RAISE insufficient_privilege USING MESSAGE = 'independent review login expired';
    END IF;
    IF NOT FOUND THEN
        INSERT INTO platform.security_audit_event(id,event_type,outcome,reason_code,details)
        VALUES (gen_random_uuid(),'FIRST_COMPANY_ADMIN_CONFIRMED','DENIED','REQUEST_MISMATCH',
                jsonb_build_object('request_id',p_request,'review_login',session_user));
        RETURN NULL;
    END IF;
    IF v_request.assignment_id IS NOT NULL THEN
        IF v_request.approved_by = session_user THEN RETURN v_request.assignment_id; END IF;
        RETURN NULL;
    END IF;
    v_now := clock_timestamp();
    -- Acquire proposer locks before evaluating the target. A session lock can
    -- wait while target membership changes or the proposer's role expires.
    SELECT least(s.step_up_expires_at, s.idle_expires_at, s.absolute_expires_at, ra.valid_until)
      INTO v_proposer_expires_at FROM platform.auth_session s
           JOIN platform.user_account ua ON ua.id = s.user_account_id AND ua.status = 'ACTIVE'
           JOIN platform.person p ON p.id = ua.person_id AND p.status = 'ACTIVE'
           JOIN platform.authenticator_credential ac
             ON ac.id = s.step_up_credential_id AND ac.user_account_id = ua.id AND ac.status = 'ACTIVE'
           JOIN platform.role_assignment ra ON ra.person_id = p.id
           JOIN platform.role r ON r.code = ra.role_code AND r.status = 'ACTIVE'
           WHERE s.id = v_request.proposal_session_id AND ua.id = v_request.proposed_by
             AND s.status = 'ACTIVE' AND s.session_policy = 'ADMINISTRATIVE'
             AND s.session_epoch = ua.session_epoch AND s.authentication_level = 'WEBAUTHN_STEP_UP'
             AND least(s.step_up_expires_at,s.idle_expires_at,s.absolute_expires_at) > v_now
             AND ra.role_code = 'GLOBAL_ADMIN' AND ra.scope_type = 'PLATFORM'
             AND ra.lifecycle_status = 'ACTIVE' AND ra.valid_from <= v_now
             AND (ra.valid_until IS NULL OR ra.valid_until > v_now)
           FOR SHARE OF s, ua, p, ac, ra, r;
    -- Keep identity and membership stable until the assignment is committed.
    -- Do not reuse FOUND from the proposer SELECT after this second SELECT.
    SELECT ua.person_id INTO v_person
      FROM platform.user_account ua
      JOIN platform.person p ON p.id = ua.person_id
      JOIN platform.company_membership cm ON cm.person_id = p.id AND cm.company_id = p_company
      JOIN platform.company c ON c.id = cm.company_id
     WHERE ua.id = p_target
     FOR SHARE OF ua, p, cm, c;
    -- Refresh the clock only after every potentially blocking row lock. The
    -- captured proposer expiry includes the role, not just the session.
    v_now := clock_timestamp();
    IF v_proposer_expires_at IS NULL OR v_proposer_expires_at <= v_now
       OR least(v_request.expires_at, v_review_expires_at) <= v_now
       OR v_person IS NULL
       OR platform.first_company_admin_target(p_company, p_target, v_now) IS DISTINCT FROM v_person
       OR EXISTS (SELECT 1 FROM platform.first_company_admin_request WHERE company_id = p_company AND assignment_id IS NOT NULL)
       OR EXISTS (SELECT 1 FROM platform.first_company_admin_request WHERE approved_by = session_user) THEN
        INSERT INTO platform.security_audit_event
            (id,event_type,outcome,actor_user_account_id,subject_user_account_id,company_id,reason_code,details)
        VALUES (gen_random_uuid(),'FIRST_COMPANY_ADMIN_CONFIRMED','DENIED',
                v_request.proposed_by,p_target,p_company,'EXPIRED_OR_INELIGIBLE',
                jsonb_build_object('request_id',p_request,'review_login',session_user));
        RETURN NULL;
    END IF;

    v_assignment := gen_random_uuid();
    INSERT INTO platform.role_assignment(id,person_id,role_code,scope_type,company_id,granted_by_user_account_id)
    VALUES(v_assignment,v_person,'COMPANY_ADMIN','COMPANY',p_company,v_request.proposed_by);
    UPDATE platform.first_company_admin_request
       SET approved_at = clock_timestamp(), approved_by = session_user, assignment_id = v_assignment WHERE id = p_request;
    INSERT INTO platform.security_audit_event
        (id,event_type,outcome,actor_user_account_id,subject_user_account_id,company_id,details)
    VALUES (gen_random_uuid(),'FIRST_COMPANY_ADMIN_CONFIRMED','SUCCESS',v_request.proposed_by,p_target,p_company,
            jsonb_build_object('request_id',p_request,'assignment_id',v_assignment,'review_login',session_user));
    RETURN v_assignment;
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION platform.first_company_admin_target(uuid, uuid, timestamptz) OWNER TO tp_owner;
ALTER FUNCTION platform.propose_first_company_admin(bytea, uuid, uuid, uuid, uuid, uuid) OWNER TO tp_owner;
ALTER FUNCTION platform.confirm_first_company_admin(uuid, uuid, uuid) OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.first_company_admin_target(uuid, uuid, timestamptz),
    platform.propose_first_company_admin(bytea, uuid, uuid, uuid, uuid, uuid),
    platform.confirm_first_company_admin(uuid, uuid, uuid)
    FROM PUBLIC, tp_runtime, tp_auth_runtime, tp_driver_auth_runtime, tp_bootstrap_runtime;
GRANT EXECUTE ON FUNCTION platform.propose_first_company_admin(bytea, uuid, uuid, uuid, uuid, uuid) TO tp_runtime;

-- +goose Down
DROP POLICY first_company_admin_company_lock ON platform.company;
DROP POLICY first_company_admin_membership_lock ON platform.company_membership;
DROP POLICY first_company_admin_person_lock ON platform.person;
DROP FUNCTION platform.confirm_first_company_admin(uuid, uuid, uuid);
DROP FUNCTION platform.propose_first_company_admin(bytea, uuid, uuid, uuid, uuid, uuid);
DROP FUNCTION platform.first_company_admin_target(uuid, uuid, timestamptz);
DROP TABLE platform.first_company_admin_request;
