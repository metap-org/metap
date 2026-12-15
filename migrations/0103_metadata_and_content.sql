-- Metadata versions, the reconciler's bookkeeping, attachments and dashboards.
-- Squashed from migrations 0000-0073 (roadmap ADR "gộp migration nền"): the schema as it stood then.

CREATE TABLE meta_attachments (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity_name text NOT NULL,
    record_id uuid NOT NULL,
    filename text NOT NULL,
    key text NOT NULL,
    size bigint NOT NULL,
    content_type text,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_dashboard_configs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    owner_user_id uuid,
    layout jsonb NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_by uuid
);

CREATE TABLE meta_metadata_versions (
    entity_name character varying(120) NOT NULL,
    hash character varying(64) NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_reconciler_backfill_progress (
    entity_name character varying(200) NOT NULL,
    op_id character varying(200) NOT NULL,
    cursor_id uuid,
    completed boolean DEFAULT false NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_reconciler_entity_status (
    entity_name character varying(200) NOT NULL,
    status character varying(20) DEFAULT 'active'::character varying NOT NULL,
    lease_owner uuid,
    lease_expires_at timestamp with time zone,
    attempts integer DEFAULT 0 NOT NULL,
    last_error text,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY meta_attachments
    ADD CONSTRAINT attachments_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_dashboard_configs
    ADD CONSTRAINT dashboard_configs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_metadata_versions
    ADD CONSTRAINT metadata_versions_pkey PRIMARY KEY (entity_name);

ALTER TABLE ONLY meta_reconciler_backfill_progress
    ADD CONSTRAINT reconciler_backfill_progress_pkey PRIMARY KEY (entity_name, op_id);

ALTER TABLE ONLY meta_reconciler_entity_status
    ADD CONSTRAINT reconciler_entity_status_pkey PRIMARY KEY (entity_name);

CREATE INDEX attachments_entity_record_idx ON meta_attachments USING btree (entity_name, record_id);

CREATE UNIQUE INDEX dashboard_configs_owner_idx ON meta_dashboard_configs USING btree (owner_user_id) NULLS NOT DISTINCT;
