-- +goose Up
-- These functions remain ungranted while the HTTP and end-to-end boundaries
-- are incomplete. Test-only grants belong exclusively to the isolated harness.
CREATE TABLE platform.company_candidate_invitation (
    id uuid PRIMARY KEY,
    company_id uuid NOT NULL REFERENCES platform.company(id),
    proposer_account_id uuid NOT NULL REFERENCES platform.user_account(id),
    proposer_person_id uuid NOT NULL REFERENCES platform.person(id),
    proposer_session_id uuid NOT NULL REFERENCES platform.auth_session(id),
    proposer_session_hash bytea NOT NULL CHECK (octet_length(proposer_session_hash)=32),
    identifier text NOT NULL CHECK (length(identifier) BETWEEN 3 AND 320),
    legal_name text NOT NULL CHECK (length(legal_name) BETWEEN 1 AND 240),
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash)=32),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at>created_at),
    consumed_at timestamptz,
    candidate_account_id uuid REFERENCES platform.user_account(id),
    CHECK (num_nonnulls(consumed_at,candidate_account_id) IN (0,2))
);
ALTER TABLE platform.company_candidate_invitation OWNER TO tp_owner;
ALTER TABLE platform.company_candidate_invitation ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.company_candidate_invitation FORCE ROW LEVEL SECURITY;
CREATE POLICY company_candidate_invitation_owner ON platform.company_candidate_invitation TO tp_owner USING (true) WITH CHECK (true);
CREATE POLICY company_candidate_membership_insert ON platform.company_membership FOR INSERT TO tp_owner
    WITH CHECK (current_setting('app.company_candidate_boundary',true)='1');
REVOKE ALL ON platform.company_candidate_invitation FROM PUBLIC,tp_runtime,tp_auth_runtime,tp_driver_auth_runtime,tp_bootstrap_runtime;

-- +goose StatementBegin
CREATE FUNCTION platform.propose_company_candidate(p_session_hash bytea,p_session uuid,p_account uuid,p_person uuid,p_company uuid,p_identifier text,p_name text,p_hash bytea,p_seconds integer)
RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,platform AS $$
DECLARE v_expiry timestamptz; v_id uuid; v_role_until timestamptz;
BEGIN
    IF NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$') THEN RAISE EXCEPTION 'invalid candidate operator' USING ERRCODE='42501'; END IF;
    IF p_session_hash IS NULL OR octet_length(p_session_hash)<>32 OR p_hash IS NULL OR octet_length(p_hash)<>32
       OR p_session IS NULL OR p_account IS NULL OR p_person IS NULL OR p_company IS NULL
       OR p_identifier IS NULL OR p_identifier<>lower(trim(p_identifier)) OR length(p_identifier) NOT BETWEEN 3 AND 320
       OR p_name IS NULL OR p_name<>trim(p_name) OR length(p_name) NOT BETWEEN 1 AND 240
       OR p_seconds IS NULL OR p_seconds NOT BETWEEN 1 AND 600 THEN RETURN NULL; END IF;
    PERFORM set_config('app.auth_internal','1',true);
    PERFORM set_config('app.first_company_admin_lock','1',true);
    IF NOT platform.verify_driver_manage_step_up(p_session_hash,p_session,p_account,p_person) THEN RETURN NULL; END IF;
    SELECT ra.valid_until INTO v_role_until FROM platform.role_assignment ra JOIN platform.role r ON r.code=ra.role_code AND r.status='ACTIVE'
      WHERE ra.person_id=p_person AND ra.role_code='GLOBAL_ADMIN' AND ra.scope_type='PLATFORM' AND ra.lifecycle_status='ACTIVE'
        AND ra.valid_from<=clock_timestamp() AND (ra.valid_until IS NULL OR ra.valid_until>clock_timestamp()) LIMIT 1 FOR SHARE OF ra,r;
    IF NOT FOUND THEN RETURN NULL; END IF;
    PERFORM 1 FROM platform.company WHERE id=p_company AND status='ACTIVE' FOR SHARE;
    IF NOT FOUND OR EXISTS (SELECT 1 FROM platform.login_identifier WHERE normalized_identifier=p_identifier) THEN RETURN NULL; END IF;
    SELECT least(step_up_expires_at,idle_expires_at,absolute_expires_at,clock_timestamp()+make_interval(secs=>p_seconds),coalesce(v_role_until,'infinity'::timestamptz))
      INTO v_expiry FROM platform.auth_session WHERE id=p_session;
    IF v_expiry<=clock_timestamp() OR NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$') OR NOT platform.verify_driver_manage_step_up(p_session_hash,p_session,p_account,p_person) THEN RETURN NULL; END IF;
    v_id:=gen_random_uuid();
    INSERT INTO platform.company_candidate_invitation(id,company_id,proposer_account_id,proposer_person_id,proposer_session_id,proposer_session_hash,identifier,legal_name,token_hash,created_at,expires_at)
      VALUES(v_id,p_company,p_account,p_person,p_session,p_session_hash,p_identifier,p_name,p_hash,clock_timestamp(),v_expiry);
    INSERT INTO platform.security_audit_event(id,event_type,outcome,actor_user_account_id,company_id,details)
      VALUES(gen_random_uuid(),'COMPANY_CANDIDATE_PROPOSED','SUCCESS',p_account,p_company,jsonb_build_object('invitation_id',v_id));
    IF NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$') THEN RAISE EXCEPTION 'candidate operator expired' USING ERRCODE='42501'; END IF;
    RETURN v_id;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION platform.consume_company_candidate(p_hash bytea,p_password_hash text,p_parameters jsonb,p_person uuid,p_account uuid,p_credential uuid)
RETURNS TABLE(user_account_id uuid,person_id uuid) LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,platform AS $$
DECLARE r platform.company_candidate_invitation%ROWTYPE; v_role_until timestamptz;
BEGIN
    IF NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$') THEN RAISE EXCEPTION 'invalid candidate operator' USING ERRCODE='42501'; END IF;
    IF p_hash IS NULL OR octet_length(p_hash)<>32 OR p_password_hash IS NULL OR p_password_hash NOT LIKE 'argon2id$%'
       OR p_parameters IS NULL OR jsonb_typeof(p_parameters)<>'object' OR p_person IS NULL OR p_account IS NULL OR p_credential IS NULL THEN RETURN; END IF;
    PERFORM set_config('app.auth_internal','1',true);
    PERFORM set_config('app.first_company_admin_lock','1',true);
    PERFORM set_config('app.company_candidate_boundary','1',true);
    SELECT * INTO r FROM platform.company_candidate_invitation WHERE token_hash=p_hash FOR UPDATE;
    IF NOT FOUND OR r.consumed_at IS NOT NULL OR r.expires_at<=clock_timestamp() THEN RETURN; END IF;
    IF NOT platform.verify_driver_manage_step_up(r.proposer_session_hash,r.proposer_session_id,r.proposer_account_id,r.proposer_person_id) THEN RETURN; END IF;
    SELECT ra.valid_until INTO v_role_until FROM platform.role_assignment ra JOIN platform.role role ON role.code=ra.role_code AND role.status='ACTIVE'
      WHERE ra.person_id=r.proposer_person_id AND ra.role_code='GLOBAL_ADMIN' AND ra.scope_type='PLATFORM' AND ra.lifecycle_status='ACTIVE'
        AND ra.valid_from<=clock_timestamp() AND (ra.valid_until IS NULL OR ra.valid_until>clock_timestamp()) LIMIT 1 FOR SHARE OF ra,role;
    IF NOT FOUND THEN RETURN; END IF;
    PERFORM 1 FROM platform.company WHERE id=r.company_id AND status='ACTIVE' FOR SHARE;
    IF NOT FOUND OR EXISTS (SELECT 1 FROM platform.login_identifier WHERE normalized_identifier=r.identifier)
       OR r.expires_at<=clock_timestamp() OR NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$') OR (v_role_until IS NOT NULL AND v_role_until<=clock_timestamp())
       OR NOT platform.verify_driver_manage_step_up(r.proposer_session_hash,r.proposer_session_id,r.proposer_account_id,r.proposer_person_id) THEN RETURN; END IF;
    INSERT INTO platform.person(id,legal_name) VALUES(p_person,r.legal_name);
    INSERT INTO platform.user_account(id,person_id,status) VALUES(p_account,p_person,'ACTIVE');
    INSERT INTO platform.login_identifier(id,user_account_id,normalized_identifier) VALUES(gen_random_uuid(),p_account,r.identifier);
    IF r.expires_at<=clock_timestamp() OR (v_role_until IS NOT NULL AND v_role_until<=clock_timestamp())
       OR NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$')
       OR NOT platform.verify_driver_manage_step_up(r.proposer_session_hash,r.proposer_session_id,r.proposer_account_id,r.proposer_person_id) THEN
        RAISE EXCEPTION 'candidate authorization expired' USING ERRCODE='42501';
    END IF;
    INSERT INTO platform.password_credential(id,user_account_id,purpose,password_hash,kdf_name,kdf_parameters) VALUES(p_credential,p_account,'LOGIN',p_password_hash,'argon2id',p_parameters);
    INSERT INTO platform.company_membership(id,company_id,person_id,status) VALUES(gen_random_uuid(),r.company_id,p_person,'ACTIVE');
    UPDATE platform.company_candidate_invitation SET consumed_at=clock_timestamp(),candidate_account_id=p_account WHERE id=r.id;
    INSERT INTO platform.security_audit_event(id,event_type,outcome,actor_user_account_id,subject_user_account_id,company_id,details)
      VALUES(gen_random_uuid(),'COMPANY_CANDIDATE_CONSUMED','SUCCESS',r.proposer_account_id,p_account,r.company_id,jsonb_build_object('invitation_id',r.id));
    IF r.expires_at<=clock_timestamp() OR (v_role_until IS NOT NULL AND v_role_until<=clock_timestamp())
       OR NOT platform.admin_recovery_operator('^tp_candidate_app_[a-f0-9]{16}$')
       OR NOT platform.verify_driver_manage_step_up(r.proposer_session_hash,r.proposer_session_id,r.proposer_account_id,r.proposer_person_id) THEN
        RAISE EXCEPTION 'candidate authorization expired' USING ERRCODE='42501';
    END IF;
    RETURN QUERY SELECT p_account,p_person;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer) OWNER TO tp_owner;
ALTER FUNCTION platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid) OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer),platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid)
    FROM PUBLIC,tp_runtime,tp_auth_runtime,tp_driver_auth_runtime,tp_bootstrap_runtime;

-- +goose Down
DROP FUNCTION platform.consume_company_candidate(bytea,text,jsonb,uuid,uuid,uuid);
DROP FUNCTION platform.propose_company_candidate(bytea,uuid,uuid,uuid,uuid,text,text,bytea,integer);
DROP POLICY company_candidate_membership_insert ON platform.company_membership;
DROP TABLE platform.company_candidate_invitation;
