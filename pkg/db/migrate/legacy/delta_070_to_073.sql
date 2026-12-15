-- Roadmap 130 (WebAuthn, PR 1): the tables a second factor other than TOTP needs.
--
-- meta_mfa_guard holds the wrong-code counter and the lock that lived on the TOTP row, so one lockout covers every
-- way of checking a second factor (a TOTP code, a recovery code, later a security key) and an account with no TOTP
-- still has somewhere to be locked. meta_webauthn_credentials is one row per registered key or passkey (an account may
-- have several; credential_id is unique across the table). meta_webauthn_ceremonies is the state of a registration or
-- an assertion that has begun and not yet finished (one use, short lived; `kind` is `register` or `login`, checked in Go).

CREATE TABLE meta_mfa_guard (
    user_id uuid NOT NULL,
    failed_attempts integer DEFAULT 0 NOT NULL,
    locked_until timestamp with time zone
);
ALTER TABLE ONLY meta_mfa_guard ADD CONSTRAINT mfa_guard_pkey PRIMARY KEY (user_id);
ALTER TABLE ONLY meta_mfa_guard
    ADD CONSTRAINT mfa_guard_user_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

INSERT INTO meta_mfa_guard (user_id, failed_attempts, locked_until)
    SELECT user_id, failed_attempts, locked_until FROM meta_mfa_factors
    WHERE failed_attempts <> 0 OR locked_until IS NOT NULL;
ALTER TABLE meta_mfa_factors DROP COLUMN failed_attempts, DROP COLUMN locked_until;

CREATE TABLE meta_webauthn_credentials (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    credential_id bytea NOT NULL,
    public_key bytea NOT NULL,
    sign_count bigint DEFAULT 0 NOT NULL,
    transports text[] DEFAULT '{}'::text[] NOT NULL,
    aaguid bytea,
    backup_eligible boolean DEFAULT false NOT NULL,
    backup_state boolean DEFAULT false NOT NULL,
    name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone
);
ALTER TABLE ONLY meta_webauthn_credentials ADD CONSTRAINT webauthn_credentials_pkey PRIMARY KEY (id);
ALTER TABLE ONLY meta_webauthn_credentials
    ADD CONSTRAINT webauthn_credentials_user_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);
CREATE UNIQUE INDEX webauthn_credentials_credential_id_key ON meta_webauthn_credentials (credential_id);
CREATE INDEX webauthn_credentials_user_id_idx ON meta_webauthn_credentials (user_id);

CREATE TABLE meta_webauthn_ceremonies (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    kind character varying(16) NOT NULL,
    session_data jsonb NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);
ALTER TABLE ONLY meta_webauthn_ceremonies ADD CONSTRAINT webauthn_ceremonies_pkey PRIMARY KEY (id);
ALTER TABLE ONLY meta_webauthn_ceremonies
    ADD CONSTRAINT webauthn_ceremonies_user_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);
CREATE INDEX webauthn_ceremonies_user_id_idx ON meta_webauthn_ceremonies (user_id);
CREATE INDEX webauthn_ceremonies_expiry_idx ON meta_webauthn_ceremonies (expires_at);
-- Roadmap 131 (passwordless sign-in with passkeys, PR 1).
--
-- passwordless marks a credential registered through the passkey flow (resident key and user verification
-- required, and the authenticator reported user verification): only those may sign a person in without a
-- password. Keys registered before this migration stay false, so they remain a second factor only.
-- A discoverable sign-in begins before anyone is known, so a ceremony may have no user yet; its id is what
-- the client hands back.

ALTER TABLE meta_webauthn_credentials ADD COLUMN passwordless boolean DEFAULT false NOT NULL;
ALTER TABLE meta_webauthn_ceremonies ALTER COLUMN user_id DROP NOT NULL;
-- How a session was opened: password, password_code, password_key, passkey, sso or invitation. NULL for
-- sessions created before this migration. Shown in the caller's session list and written to the audit
-- trail with the sign-in.
ALTER TABLE meta_sessions ADD COLUMN sign_in_method character varying(24);
