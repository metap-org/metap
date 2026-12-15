-- Accounts and access: members and their sessions, roles and policies, invitations, resets, API keys, preferences, per-tenant configuration, secrets and credentials.
-- Squashed from migrations 0000-0073 (roadmap ADR "gộp migration nền"): the schema as it stood then.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE meta_api_keys (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    member_id uuid NOT NULL,
    name character varying(200) NOT NULL,
    prefix character varying(16) NOT NULL,
    token_hash bytea NOT NULL,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    last_used_at timestamp with time zone,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_deletion_cancel_tokens (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    token_hash bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone
);

CREATE TABLE meta_invitations (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    member_id uuid NOT NULL,
    user_id uuid NOT NULL,
    new_identity boolean NOT NULL,
    token_hash bytea NOT NULL,
    invited_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    accepted_at timestamp with time zone,
    revoked_at timestamp with time zone
);

CREATE TABLE meta_owner_recoveries (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    new_owner_member uuid NOT NULL,
    requested_by uuid NOT NULL,
    requested_by_email text NOT NULL,
    reason text NOT NULL,
    effective_at timestamp with time zone NOT NULL,
    cancelled_at timestamp with time zone,
    cancelled_by uuid,
    completed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_password_resets (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    token_hash bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone
);

CREATE TABLE meta_policies (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity character varying(120) NOT NULL,
    action character varying(120) NOT NULL,
    roles jsonb,
    condition jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    created_by uuid,
    field character varying(120),
    subject character varying(20) DEFAULT 'context'::character varying NOT NULL,
    effect character varying(10) DEFAULT 'allow'::character varying NOT NULL
);

CREATE TABLE meta_role_assignments (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    role character varying(80) NOT NULL,
    scope_type character varying(80) NOT NULL,
    scope_id character varying(200) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    created_by uuid,
    CONSTRAINT role_assignments_scope_id_check CHECK (((scope_id)::text <> ''::text)),
    CONSTRAINT role_assignments_scope_type_check CHECK (((scope_type)::text ~ '^[a-z][a-z0-9_]*$'::text))
);

CREATE TABLE meta_roles (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    name character varying(80) NOT NULL,
    label character varying(200),
    description text,
    builtin boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    created_by uuid,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_sessions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    member_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    ip character varying(64),
    user_agent character varying(300),
    revoked_at timestamp with time zone,
    sign_in_method character varying(24)
);

CREATE TABLE meta_tenant_configs (
    key text NOT NULL,
    value jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_tenant_credentials (
    id uuid NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    kind text NOT NULL,
    source text NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    username text DEFAULT ''::text NOT NULL
);

CREATE TABLE meta_tenant_secrets (
    ref text NOT NULL,
    ciphertext bytea NOT NULL,
    nonce bytea NOT NULL,
    key_id text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_user_preferences (
    user_id uuid NOT NULL,
    locale character varying(20) DEFAULT 'en'::character varying NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_user_roles (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    role character varying(80) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    created_by uuid
);

CREATE TABLE meta_users (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    email character varying(320) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    auth_provider text DEFAULT 'local'::text NOT NULL,
    external_subject text,
    display_name character varying(200),
    status text DEFAULT 'active'::text NOT NULL,
    sessions_revoked_at timestamp with time zone,
    last_login_at timestamp with time zone,
    invited_by uuid,
    deleted_at timestamp with time zone,
    is_owner boolean DEFAULT false NOT NULL,
    password_hash text,
    failed_logins integer DEFAULT 0 NOT NULL,
    locked_until timestamp with time zone,
    CONSTRAINT users_status_check CHECK ((status = ANY (ARRAY['invited'::text, 'active'::text, 'disabled'::text])))
);

ALTER TABLE ONLY meta_api_keys
    ADD CONSTRAINT api_keys_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_api_keys
    ADD CONSTRAINT api_keys_token_hash_key UNIQUE (token_hash);

ALTER TABLE ONLY meta_deletion_cancel_tokens
    ADD CONSTRAINT deletion_cancel_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_invitations
    ADD CONSTRAINT invitations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_owner_recoveries
    ADD CONSTRAINT owner_recoveries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_password_resets
    ADD CONSTRAINT password_resets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_policies
    ADD CONSTRAINT policies_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_role_assignments
    ADD CONSTRAINT role_assignments_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_roles
    ADD CONSTRAINT roles_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_sessions
    ADD CONSTRAINT sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_tenant_configs
    ADD CONSTRAINT tenant_configs_pkey PRIMARY KEY (key);

ALTER TABLE ONLY meta_tenant_credentials
    ADD CONSTRAINT tenant_credentials_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_tenant_secrets
    ADD CONSTRAINT tenant_secrets_pkey PRIMARY KEY (ref);

ALTER TABLE ONLY meta_user_preferences
    ADD CONSTRAINT user_preferences_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY meta_user_roles
    ADD CONSTRAINT user_roles_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

CREATE INDEX api_keys_member_idx ON meta_api_keys USING btree (member_id);

CREATE UNIQUE INDEX deletion_cancel_tokens_hash_unique ON meta_deletion_cancel_tokens USING btree (token_hash);

CREATE INDEX invitations_member_idx ON meta_invitations USING btree (member_id);

CREATE UNIQUE INDEX invitations_token_hash_unique ON meta_invitations USING btree (token_hash);

CREATE INDEX meta_invitations_user_id_idx ON meta_invitations USING btree (user_id);

CREATE UNIQUE INDEX owner_recoveries_one_pending ON meta_owner_recoveries USING btree ((true)) WHERE ((cancelled_at IS NULL) AND (completed_at IS NULL));

CREATE UNIQUE INDEX password_resets_token_hash_unique ON meta_password_resets USING btree (token_hash);

CREATE INDEX password_resets_user_created_idx ON meta_password_resets USING btree (user_id, created_at);

CREATE INDEX policies_entity_action_idx ON meta_policies USING btree (entity, action);

CREATE INDEX role_assignments_scope_idx ON meta_role_assignments USING btree (scope_type, scope_id);

CREATE UNIQUE INDEX role_assignments_unique ON meta_role_assignments USING btree (user_id, role, scope_type, scope_id);

CREATE UNIQUE INDEX roles_name_unique ON meta_roles USING btree (name);

CREATE INDEX sessions_expiry_idx ON meta_sessions USING btree (expires_at);

CREATE INDEX sessions_user_idx ON meta_sessions USING btree (user_id, created_at DESC);

CREATE UNIQUE INDEX tenant_credentials_name_idx ON meta_tenant_credentials USING btree (lower(name));

CREATE INDEX user_roles_user_idx ON meta_user_roles USING btree (user_id);

CREATE UNIQUE INDEX user_roles_user_role_unique ON meta_user_roles USING btree (user_id, role);

CREATE UNIQUE INDEX users_email_unique ON meta_users USING btree (lower((email)::text)) WHERE (deleted_at IS NULL);

CREATE UNIQUE INDEX users_external_subject_idx ON meta_users USING btree (auth_provider, external_subject) WHERE (external_subject IS NOT NULL);

CREATE UNIQUE INDEX users_one_owner ON meta_users USING btree ((true)) WHERE (is_owner AND (deleted_at IS NULL));

ALTER TABLE ONLY meta_api_keys
    ADD CONSTRAINT api_keys_member_id_fkey FOREIGN KEY (member_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_invitations
    ADD CONSTRAINT invitations_identity_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_invitations
    ADD CONSTRAINT invitations_member_id_fkey FOREIGN KEY (member_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_password_resets
    ADD CONSTRAINT password_resets_identity_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

ALTER TABLE ONLY meta_sessions
    ADD CONSTRAINT sessions_identity_id_fkey FOREIGN KEY (user_id) REFERENCES meta_users(id);

-- The built-in roles.
INSERT INTO meta_roles (name, builtin) VALUES ('admin', true), ('platform_admin', true);
