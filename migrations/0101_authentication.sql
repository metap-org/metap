-- Authentication: second factors (authenticator app, recovery codes, security keys and passkeys), single sign-on, the OAuth2 server and support access.
-- Squashed from migrations 0000-0073 (roadmap ADR "gộp migration nền"): the schema as it stood then.

CREATE TABLE meta_mfa_challenges (
    token_hash bytea NOT NULL,
    user_id uuid NOT NULL,
    purpose character varying(16) NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_mfa_factors (
    user_id uuid NOT NULL,
    secret text NOT NULL,
    confirmed_at timestamp with time zone,
    last_used_step bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_mfa_guard (
    user_id uuid NOT NULL,
    failed_attempts integer DEFAULT 0 NOT NULL,
    locked_until timestamp with time zone
);

CREATE TABLE meta_mfa_recovery_codes (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    code_hash bytea NOT NULL,
    used_at timestamp with time zone
);

CREATE TABLE meta_oauth_authorization_codes (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    code_hash text NOT NULL,
    client_id uuid NOT NULL,
    user_id uuid NOT NULL,
    redirect_uri text NOT NULL,
    scope text DEFAULT ''::text NOT NULL,
    code_challenge text,
    code_challenge_method text,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_oauth_clients (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    client_id text NOT NULL,
    client_secret_hash text NOT NULL,
    name text NOT NULL,
    redirect_uris text[] NOT NULL,
    allowed_scopes text[] DEFAULT '{}'::text[] NOT NULL,
    is_confidential boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    service_user_id uuid
);

CREATE TABLE meta_oauth_consents (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    client_id uuid NOT NULL,
    user_id uuid NOT NULL,
    scope text DEFAULT ''::text NOT NULL,
    granted_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_oauth_pending_authorizations (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    client_id uuid NOT NULL,
    user_id uuid NOT NULL,
    redirect_uri text NOT NULL,
    scope text DEFAULT ''::text NOT NULL,
    code_challenge text,
    code_challenge_method text,
    client_state text,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_oauth_refresh_tokens (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    token_hash text NOT NULL,
    client_id uuid NOT NULL,
    user_id uuid NOT NULL,
    scope text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    replaced_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_sso_domains (
    domain text NOT NULL,
    token text NOT NULL,
    verified_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_sso_states (
    state text NOT NULL,
    nonce text NOT NULL,
    pkce_verifier text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_support_grants (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    granted_by uuid NOT NULL,
    reason text NOT NULL,
    role character varying(100) NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_support_sessions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    grant_id uuid NOT NULL,
    member_id uuid NOT NULL,
    key_id uuid NOT NULL,
    started_by uuid NOT NULL,
    started_by_email text NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_tenant_auth_configs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    provider_kind text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    config jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_webauthn_ceremonies (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid,
    kind character varying(16) NOT NULL,
    session_data jsonb NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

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
    last_used_at timestamp with time zone,
    passwordless boolean DEFAULT false NOT NULL
);

ALTER TABLE ONLY meta_mfa_challenges
    ADD CONSTRAINT mfa_challenges_pkey PRIMARY KEY (token_hash);

ALTER TABLE ONLY meta_mfa_factors
    ADD CONSTRAINT mfa_factors_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY meta_mfa_guard
    ADD CONSTRAINT mfa_guard_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY meta_mfa_recovery_codes
    ADD CONSTRAINT mfa_recovery_codes_identity_id_code_hash_key UNIQUE (user_id, code_hash);

ALTER TABLE ONLY meta_mfa_recovery_codes
    ADD CONSTRAINT mfa_recovery_codes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_oauth_authorization_codes
    ADD CONSTRAINT oauth_authorization_codes_code_hash_key UNIQUE (code_hash);

ALTER TABLE ONLY meta_oauth_authorization_codes
    ADD CONSTRAINT oauth_authorization_codes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_oauth_clients
    ADD CONSTRAINT oauth_clients_client_id_key UNIQUE (client_id);

ALTER TABLE ONLY meta_oauth_clients
    ADD CONSTRAINT oauth_clients_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_oauth_consents
    ADD CONSTRAINT oauth_consents_client_id_user_id_key UNIQUE (client_id, user_id);

ALTER TABLE ONLY meta_oauth_consents
    ADD CONSTRAINT oauth_consents_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_oauth_pending_authorizations
    ADD CONSTRAINT oauth_pending_authorizations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_oauth_refresh_tokens
    ADD CONSTRAINT oauth_refresh_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_oauth_refresh_tokens
    ADD CONSTRAINT oauth_refresh_tokens_token_hash_key UNIQUE (token_hash);

ALTER TABLE ONLY meta_sso_domains
    ADD CONSTRAINT sso_domains_pkey PRIMARY KEY (domain);

ALTER TABLE ONLY meta_sso_states
    ADD CONSTRAINT sso_states_pkey PRIMARY KEY (state);

ALTER TABLE ONLY meta_support_grants
    ADD CONSTRAINT support_grants_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_support_sessions
    ADD CONSTRAINT support_sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_tenant_auth_configs
    ADD CONSTRAINT tenant_auth_configs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_tenant_auth_configs
    ADD CONSTRAINT tenant_auth_configs_provider_kind_key UNIQUE (provider_kind);

ALTER TABLE ONLY meta_webauthn_ceremonies
    ADD CONSTRAINT webauthn_ceremonies_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_webauthn_credentials
    ADD CONSTRAINT webauthn_credentials_pkey PRIMARY KEY (id);

CREATE INDEX meta_mfa_challenges_user_id_idx ON meta_mfa_challenges USING btree (user_id);

CREATE INDEX meta_oauth_authorization_codes_client_id_idx ON meta_oauth_authorization_codes USING btree (client_id);

CREATE INDEX meta_oauth_clients_service_user_id_idx ON meta_oauth_clients USING btree (service_user_id);

CREATE INDEX meta_oauth_pending_authorizations_client_id_idx ON meta_oauth_pending_authorizations USING btree (client_id);

CREATE INDEX meta_oauth_refresh_tokens_replaced_by_idx ON meta_oauth_refresh_tokens USING btree (replaced_by);

CREATE INDEX mfa_challenges_expiry_idx ON meta_mfa_challenges USING btree (expires_at);

CREATE INDEX oauth_refresh_tokens_client_user_idx ON meta_oauth_refresh_tokens USING btree (client_id, user_id);

CREATE UNIQUE INDEX sso_domains_one_owner_idx ON meta_sso_domains USING btree (domain) WHERE (verified_at IS NOT NULL);

CREATE INDEX sso_states_expiry_idx ON meta_sso_states USING btree (expires_at);

CREATE INDEX support_grants_created_idx ON meta_support_grants USING btree (created_at DESC);

CREATE INDEX support_sessions_grant_idx ON meta_support_sessions USING btree (grant_id);

CREATE INDEX webauthn_ceremonies_expiry_idx ON meta_webauthn_ceremonies USING btree (expires_at);

CREATE INDEX webauthn_ceremonies_user_id_idx ON meta_webauthn_ceremonies USING btree (user_id);

CREATE UNIQUE INDEX webauthn_credentials_credential_id_key ON meta_webauthn_credentials USING btree (credential_id);

CREATE INDEX webauthn_credentials_user_id_idx ON meta_webauthn_credentials USING btree (user_id);

ALTER TABLE ONLY meta_mfa_challenges
    ADD CONSTRAINT mfa_challenges_identity_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_mfa_factors
    ADD CONSTRAINT mfa_factors_identity_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_mfa_guard
    ADD CONSTRAINT mfa_guard_user_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_mfa_recovery_codes
    ADD CONSTRAINT mfa_recovery_codes_identity_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_oauth_authorization_codes
    ADD CONSTRAINT oauth_authorization_codes_client_id_fkey FOREIGN KEY (client_id) REFERENCES meta_oauth_clients(id);

ALTER TABLE ONLY meta_oauth_clients
    ADD CONSTRAINT oauth_clients_service_user_id_fkey FOREIGN KEY (service_user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_oauth_consents
    ADD CONSTRAINT oauth_consents_client_id_fkey FOREIGN KEY (client_id) REFERENCES meta_oauth_clients(id);

ALTER TABLE ONLY meta_oauth_pending_authorizations
    ADD CONSTRAINT oauth_pending_authorizations_client_id_fkey FOREIGN KEY (client_id) REFERENCES meta_oauth_clients(id);

ALTER TABLE ONLY meta_oauth_refresh_tokens
    ADD CONSTRAINT oauth_refresh_tokens_client_id_fkey FOREIGN KEY (client_id) REFERENCES meta_oauth_clients(id);

ALTER TABLE ONLY meta_oauth_refresh_tokens
    ADD CONSTRAINT oauth_refresh_tokens_replaced_by_fkey FOREIGN KEY (replaced_by) REFERENCES meta_oauth_refresh_tokens(id);

ALTER TABLE ONLY meta_support_sessions
    ADD CONSTRAINT support_sessions_grant_id_fkey FOREIGN KEY (grant_id) REFERENCES meta_support_grants(id);

ALTER TABLE ONLY meta_webauthn_ceremonies
    ADD CONSTRAINT webauthn_ceremonies_user_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_webauthn_credentials
    ADD CONSTRAINT webauthn_credentials_user_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);
