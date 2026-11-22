-- +goose Up
-- Only the database owner/migrator may change this setting. Absence defaults
-- to production; no client- or session-controlled setting is consulted.
CREATE TABLE platform.temporary_role_lifetime_policy (
    policy_key text PRIMARY KEY CHECK (policy_key = 'default'),
    mode text NOT NULL CHECK (mode IN ('PRODUCTION', 'DEMO'))
);
ALTER TABLE platform.temporary_role_lifetime_policy OWNER TO tp_owner;
ALTER TABLE platform.temporary_role_lifetime_policy ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.temporary_role_lifetime_policy FORCE ROW LEVEL SECURITY;
CREATE POLICY temporary_role_lifetime_owner ON platform.temporary_role_lifetime_policy
    TO tp_owner USING (true) WITH CHECK (true);
REVOKE ALL ON platform.temporary_role_lifetime_policy FROM PUBLIC, tp_runtime,
    tp_auth_runtime, tp_driver_auth_runtime, tp_bootstrap_runtime;
INSERT INTO platform.temporary_role_lifetime_policy(policy_key, mode) VALUES ('default', 'PRODUCTION');

-- +goose StatementBegin
CREATE FUNCTION platform.audit_temporary_role_lifetime_policy() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
BEGIN
    IF TG_OP = 'TRUNCATE' THEN
        RAISE EXCEPTION 'temporary role lifetime policy cannot be truncated' USING ERRCODE = '42501';
    END IF;
    INSERT INTO platform.security_audit_event(id,event_type,outcome,details)
    VALUES (gen_random_uuid(),'TEMPORARY_ROLE_LIFETIME_POLICY_CHANGED','SUCCESS',
        jsonb_build_object('operator',session_user,'operation',TG_OP,
                           'previous_mode',CASE WHEN TG_OP = 'INSERT' THEN NULL ELSE OLD.mode END,
                           'new_mode',CASE WHEN TG_OP = 'DELETE' THEN NULL ELSE NEW.mode END));
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION platform.audit_temporary_role_lifetime_policy() OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.audit_temporary_role_lifetime_policy() FROM PUBLIC;
CREATE TRIGGER temporary_role_lifetime_audit AFTER INSERT OR UPDATE OR DELETE
    ON platform.temporary_role_lifetime_policy FOR EACH ROW
    EXECUTE FUNCTION platform.audit_temporary_role_lifetime_policy();
CREATE TRIGGER temporary_role_lifetime_no_truncate BEFORE TRUNCATE
    ON platform.temporary_role_lifetime_policy FOR EACH STATEMENT
    EXECUTE FUNCTION platform.audit_temporary_role_lifetime_policy();

-- +goose StatementBegin
CREATE FUNCTION platform.temporary_role_max_lifetime() RETURNS interval
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
BEGIN
    -- Snapshot isolation can retain a stale DEMO policy after it is tightened.
    -- Reject it even for short-lived roles rather than trusting that snapshot.
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'temporary role operations require read committed isolation'
            USING ERRCODE = '25001';
    END IF;
    -- Shared table locks survive until transaction end and conflict with all
    -- policy writes, including insertion when the policy row is absent.
    LOCK TABLE platform.temporary_role_lifetime_policy IN SHARE MODE;
    RETURN CASE WHEN EXISTS (SELECT 1 FROM platform.temporary_role_lifetime_policy
                              WHERE policy_key = 'default' AND mode = 'DEMO')
                THEN interval '4 hours' ELSE interval '30 minutes' END;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION platform.temporary_role_max_lifetime() OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.temporary_role_max_lifetime() FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION platform.admin_recovery_operator(p_pattern text) RETURNS boolean
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, platform AS $$
    SELECT EXISTS (
        SELECT 1 FROM pg_roles r WHERE r.rolname = session_user AND r.rolname ~ p_pattern
          AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolinherit)
          AND r.rolvaliduntil > clock_timestamp() AND r.rolvaliduntil <= clock_timestamp() + platform.temporary_role_max_lifetime()
          AND NOT EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid)
    );
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION platform.confirm_first_company_admin(p_request uuid, p_company uuid, p_target uuid)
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
          AND r.rolvaliduntil > clock_timestamp() AND r.rolvaliduntil <= clock_timestamp() + platform.temporary_role_max_lifetime()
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
    IF v_review_expires_at <= clock_timestamp() OR NOT platform.admin_recovery_operator('^tp_first_admin_review_[a-f0-9]{16}$') THEN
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
    IF NOT platform.admin_recovery_operator('^tp_first_admin_review_[a-f0-9]{16}$')
       OR v_proposer_expires_at IS NULL OR v_proposer_expires_at <= v_now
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

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION platform.confirm_first_company_admin(p_request uuid, p_company uuid, p_target uuid)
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION platform.admin_recovery_operator(p_pattern text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
    SELECT EXISTS (
        SELECT 1 FROM pg_roles r WHERE r.rolname = session_user AND r.rolname ~ p_pattern
          AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolinherit)
          AND r.rolvaliduntil > clock_timestamp() AND r.rolvaliduntil <= clock_timestamp() + interval '30 minutes'
          AND NOT EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid)
    );
$$;
-- +goose StatementEnd
DROP FUNCTION platform.temporary_role_max_lifetime();
DROP TRIGGER temporary_role_lifetime_audit ON platform.temporary_role_lifetime_policy;
DROP TRIGGER temporary_role_lifetime_no_truncate ON platform.temporary_role_lifetime_policy;
DROP FUNCTION platform.audit_temporary_role_lifetime_policy();
DROP TABLE platform.temporary_role_lifetime_policy;
