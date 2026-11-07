-- +goose Up
-- The caller supplies the hash of the authenticated HTTP session, not a
-- client-supplied assurance level. Share locks serialize the grant with
-- changes to that session, its account and step-up credential.
-- +goose StatementBegin
CREATE FUNCTION platform.verify_driver_manage_step_up(
    p_token_hash bytea, p_session_id uuid, p_account_id uuid, p_person_id uuid
) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, platform
AS $$
DECLARE
    v_now timestamptz;
    v_session platform.auth_session%ROWTYPE;
BEGIN
    IF p_token_hash IS NULL OR octet_length(p_token_hash) <> 32 THEN
        RETURN false;
    END IF;

    SELECT s.* INTO v_session
    FROM platform.auth_session s
    JOIN platform.user_account ua ON ua.id = s.user_account_id
    JOIN platform.person p ON p.id = ua.person_id
    JOIN platform.authenticator_credential ac
      ON ac.id = s.step_up_credential_id AND ac.user_account_id = ua.id
    WHERE s.token_hash = p_token_hash AND s.id = p_session_id
      AND ua.id = p_account_id AND p.id = p_person_id
      AND s.session_epoch = ua.session_epoch
      AND s.status = 'ACTIVE' AND s.session_policy = 'ADMINISTRATIVE'
      AND s.authentication_level = 'WEBAUTHN_STEP_UP'
      AND ua.status = 'ACTIVE' AND p.status = 'ACTIVE' AND ac.status = 'ACTIVE'
    FOR SHARE OF s, ua, ac;
    IF NOT FOUND THEN
        RETURN false;
    END IF;

    v_now := clock_timestamp();
    RETURN v_session.step_up_expires_at > v_now
       AND v_session.idle_expires_at > v_now
       AND v_session.absolute_expires_at > v_now;
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION platform.verify_driver_manage_step_up(bytea, uuid, uuid, uuid) OWNER TO tp_owner;
REVOKE ALL ON FUNCTION platform.verify_driver_manage_step_up(bytea, uuid, uuid, uuid)
    FROM PUBLIC, tp_auth_runtime, tp_driver_auth_runtime, tp_bootstrap_runtime;
GRANT EXECUTE ON FUNCTION platform.verify_driver_manage_step_up(bytea, uuid, uuid, uuid)
    TO tp_runtime;

-- +goose Down
DROP FUNCTION platform.verify_driver_manage_step_up(bytea, uuid, uuid, uuid);
