-- Undo 0066: bring the five tables back, empty.

\restrict 14zE41kmw41LlFNjtaZ5LJXr2i5ve79FhpLYcOEH6KhuybP9RmeWVsmQi5iIra7
CREATE TABLE meta_low_code_entity_drafts (
    entity_name character varying(200) NOT NULL,
    definition jsonb NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    tenant_id uuid NOT NULL
);
CREATE TABLE meta_low_code_entity_versions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity_name character varying(200) NOT NULL,
    definition jsonb NOT NULL,
    version_number integer NOT NULL,
    published_at timestamp with time zone DEFAULT now() NOT NULL,
    restored_from_version integer,
    tenant_id uuid NOT NULL
);
CREATE TABLE meta_low_code_metadata_audit_events (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity_name character varying(200) NOT NULL,
    action character varying(20) NOT NULL,
    actor_user_id text,
    actor_tenant_id text NOT NULL,
    version_number integer,
    restored_from_version integer,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL
);
CREATE TABLE meta_lowcode_impersonation_sessions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    admin_user_id uuid NOT NULL,
    target_tenant_id uuid NOT NULL,
    granted_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone
);
CREATE TABLE meta_reconciler_entity_deployments (
    tenant_id uuid NOT NULL,
    entity_name character varying(200) NOT NULL,
    desired_version bigint DEFAULT 0 NOT NULL,
    applied_version bigint,
    status character varying(20) DEFAULT 'pending'::character varying NOT NULL,
    failure_class character varying(20),
    attempts integer DEFAULT 0 NOT NULL,
    last_error text,
    priority_tier integer DEFAULT 0 NOT NULL,
    lease_worker text,
    lease_heartbeat timestamp with time zone,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);
ALTER TABLE ONLY meta_low_code_entity_drafts
    ADD CONSTRAINT low_code_entity_drafts_pkey PRIMARY KEY (tenant_id, entity_name);
ALTER TABLE ONLY meta_low_code_entity_versions
    ADD CONSTRAINT low_code_entity_versions_pkey PRIMARY KEY (id);
ALTER TABLE ONLY meta_low_code_entity_versions
    ADD CONSTRAINT low_code_entity_versions_tenant_entity_version_unique UNIQUE (tenant_id, entity_name, version_number);
ALTER TABLE ONLY meta_low_code_metadata_audit_events
    ADD CONSTRAINT low_code_metadata_audit_events_pkey PRIMARY KEY (id);
ALTER TABLE ONLY meta_lowcode_impersonation_sessions
    ADD CONSTRAINT lowcode_impersonation_sessions_pkey PRIMARY KEY (id);
ALTER TABLE ONLY meta_reconciler_entity_deployments
    ADD CONSTRAINT reconciler_entity_deployments_pkey PRIMARY KEY (tenant_id, entity_name);
CREATE INDEX low_code_entity_versions_tenant_entity_idx ON meta_low_code_entity_versions USING btree (tenant_id, entity_name);
CREATE INDEX low_code_metadata_audit_events_entity_idx ON meta_low_code_metadata_audit_events USING btree (entity_name, occurred_at);
CREATE INDEX lowcode_impersonation_sessions_active_idx ON meta_lowcode_impersonation_sessions USING btree (target_tenant_id, expires_at) WHERE (revoked_at IS NULL);
CREATE INDEX reconciler_entity_deployments_due_idx ON meta_reconciler_entity_deployments USING btree (entity_name, status) WHERE ((status)::text = ANY ((ARRAY['pending'::character varying, 'failed'::character varying])::text[]));
\unrestrict 14zE41kmw41LlFNjtaZ5LJXr2i5ve79FhpLYcOEH6KhuybP9RmeWVsmQi5iIra7
