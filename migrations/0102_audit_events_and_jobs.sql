-- Audit trail (hash chain, partitions), the outbox, workflow runs and events, and cron jobs.
-- Squashed from migrations 0000-0073 (roadmap ADR "gộp migration nền"): the schema as it stood then.

CREATE FUNCTION meta_audit_entry_hash(prev bytea, seq bigint, id uuid, entity character varying, record uuid, action character varying, transition character varying, actor uuid, reason text, diff jsonb, version integer, occurred timestamp with time zone, parent_entity character varying, parent_id uuid) RETURNS bytea
    LANGUAGE sql IMMUTABLE
    AS $$
    SELECT sha256(
        coalesce(prev, '\x00'::bytea) ||
        convert_to(concat_ws(E'\x1f',
            seq::text, id::text, entity, record::text, action,
            coalesce(transition, ''), coalesce(actor::text, ''), coalesce(reason, ''),
            diff::text, coalesce(version::text, ''),
            to_char(occurred AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US'),
            coalesce(parent_entity, ''), coalesce(parent_id::text, '')), 'UTF8'))
$$;

CREATE FUNCTION meta_ensure_audit_partitions(from_month date, months_ahead integer) RETURNS integer
    LANGUAGE plpgsql
    AS $$
DECLARE
    m date := date_trunc('month', from_month)::date;
    last_month date := (date_trunc('month', now() AT TIME ZONE 'UTC') + make_interval(months => months_ahead))::date;
    part text;
    created integer := 0;
BEGIN
    WHILE m <= last_month LOOP
        part := 'meta_audit_trail_entries_' || to_char(m, 'YYYYMM');
        IF to_regclass(part) IS NULL THEN
            EXECUTE format('CREATE TABLE %I (LIKE meta_audit_trail_entries INCLUDING DEFAULTS)', part);
            EXECUTE format(
                'WITH moved AS (DELETE FROM meta_audit_trail_entries_default
                   WHERE occurred_at >= %L::timestamptz AND occurred_at < %L::timestamptz RETURNING *)
                 INSERT INTO %I SELECT * FROM moved',
                m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC', part);
            EXECUTE format(
                'ALTER TABLE meta_audit_trail_entries ATTACH PARTITION %I FOR VALUES FROM (%L) TO (%L)',
                part, m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC');
            created := created + 1;
        END IF;
        m := (m + interval '1 month')::date;
    END LOOP;
    RETURN created;
END;
$$;

CREATE TABLE meta_audit_chain_heads (
    seq bigint NOT NULL,
    hash bytea NOT NULL,
    singleton boolean DEFAULT true NOT NULL,
    CONSTRAINT audit_chain_heads_singleton_check CHECK (singleton)
);

CREATE TABLE meta_audit_trail_entries (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity character varying(200) NOT NULL,
    record_id uuid NOT NULL,
    action character varying(20) NOT NULL,
    transition_action character varying(80),
    actor_user_id uuid,
    reason text,
    diff jsonb DEFAULT '{}'::jsonb NOT NULL,
    version_after integer,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL,
    parent_entity character varying(200),
    parent_id uuid,
    seq bigint,
    prev_hash bytea,
    hash bytea
)
PARTITION BY RANGE (occurred_at);

CREATE TABLE meta_audit_trail_entries_default (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity character varying(200) NOT NULL,
    record_id uuid NOT NULL,
    action character varying(20) NOT NULL,
    transition_action character varying(80),
    actor_user_id uuid,
    reason text,
    diff jsonb DEFAULT '{}'::jsonb NOT NULL,
    version_after integer,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL,
    parent_entity character varying(200),
    parent_id uuid,
    seq bigint,
    prev_hash bytea,
    hash bytea
);

CREATE TABLE meta_cron_job_runs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    job_id uuid NOT NULL,
    status character varying(20) NOT NULL,
    scheduled_for timestamp with time zone NOT NULL,
    started_at timestamp with time zone,
    finished_at timestamp with time zone,
    error text,
    response_summary jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    attempt integer DEFAULT 1 NOT NULL,
    trigger_event_id uuid,
    lease_token uuid,
    lease_expires_at timestamp with time zone
);

CREATE TABLE meta_cron_jobs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    name character varying(200) NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    cron_expr character varying(120),
    timezone character varying(80) DEFAULT 'UTC'::character varying NOT NULL,
    target_type character varying(40) NOT NULL,
    target_config jsonb NOT NULL,
    next_run_at timestamp with time zone,
    last_run_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    created_by uuid,
    dispatch_mode character varying(20) DEFAULT 'outbox'::character varying NOT NULL,
    trigger_type character varying(20) DEFAULT 'schedule'::character varying NOT NULL,
    trigger_config jsonb,
    max_attempts integer DEFAULT 1 NOT NULL,
    retry_backoff_seconds integer DEFAULT 30 NOT NULL
);

CREATE TABLE meta_outbox_events (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    topic character varying(200) NOT NULL,
    aggregate_type character varying(120) NOT NULL,
    aggregate_id uuid NOT NULL,
    payload jsonb NOT NULL,
    published_at timestamp with time zone,
    attempts integer DEFAULT 0 NOT NULL,
    last_error text,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_workflow_events (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    entity character varying(120) NOT NULL,
    record_id uuid NOT NULL,
    action character varying(80) NOT NULL,
    from_state character varying(80) NOT NULL,
    to_state character varying(80) NOT NULL,
    actor uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE meta_workflow_runs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    job_id uuid NOT NULL,
    cron_job_run_id uuid NOT NULL,
    status character varying(20) DEFAULT 'running'::character varying NOT NULL,
    current_step_index integer DEFAULT 0 NOT NULL,
    total_steps integer NOT NULL,
    context jsonb DEFAULT '{}'::jsonb NOT NULL,
    error text,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    wait_entity text,
    wait_action text,
    wait_record_event text
);

ALTER TABLE ONLY meta_audit_trail_entries ATTACH PARTITION meta_audit_trail_entries_default DEFAULT;

ALTER TABLE ONLY meta_audit_chain_heads
    ADD CONSTRAINT audit_chain_heads_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY meta_audit_trail_entries
    ADD CONSTRAINT audit_trail_entries_pkey PRIMARY KEY (id, occurred_at);

ALTER TABLE ONLY meta_audit_trail_entries_default
    ADD CONSTRAINT audit_trail_entries_default_pkey PRIMARY KEY (id, occurred_at);

ALTER TABLE ONLY meta_cron_job_runs
    ADD CONSTRAINT cron_job_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_cron_jobs
    ADD CONSTRAINT cron_jobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_outbox_events
    ADD CONSTRAINT outbox_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_workflow_events
    ADD CONSTRAINT workflow_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY meta_workflow_runs
    ADD CONSTRAINT workflow_runs_pkey PRIMARY KEY (id);

CREATE INDEX audit_trail_entries_entity_record_idx ON ONLY meta_audit_trail_entries USING btree (entity, record_id, occurred_at);

CREATE INDEX audit_trail_entries_default_entity_record_id_occurred_at_idx ON meta_audit_trail_entries_default USING btree (entity, record_id, occurred_at);

CREATE INDEX audit_trail_entries_time_idx ON ONLY meta_audit_trail_entries USING btree (occurred_at DESC, id DESC);

CREATE INDEX audit_trail_entries_default_occurred_at_id_idx ON meta_audit_trail_entries_default USING btree (occurred_at DESC, id DESC);

CREATE INDEX audit_trail_entries_parent_idx ON ONLY meta_audit_trail_entries USING btree (parent_entity, parent_id, occurred_at);

CREATE INDEX audit_trail_entries_default_parent_entity_parent_id_occurre_idx ON meta_audit_trail_entries_default USING btree (parent_entity, parent_id, occurred_at);

CREATE INDEX audit_trail_entries_seq_idx ON ONLY meta_audit_trail_entries USING btree (seq);

CREATE INDEX audit_trail_entries_default_seq_idx ON meta_audit_trail_entries_default USING btree (seq);

CREATE INDEX cron_job_runs_created_idx ON meta_cron_job_runs USING btree (created_at);

CREATE INDEX cron_job_runs_job_created_idx ON meta_cron_job_runs USING btree (job_id, created_at);

CREATE INDEX cron_job_runs_pending_retry_idx ON meta_cron_job_runs USING btree (status, scheduled_for) WHERE (attempt > 1);

CREATE UNIQUE INDEX cron_job_runs_trigger_event_uniq ON meta_cron_job_runs USING btree (job_id, trigger_event_id) WHERE (trigger_event_id IS NOT NULL);

CREATE INDEX cron_jobs_due_idx ON meta_cron_jobs USING btree (enabled, next_run_at);

CREATE INDEX cron_jobs_on_transition_idx ON meta_cron_jobs USING btree (trigger_type, enabled) WHERE ((trigger_type)::text = 'on_transition'::text);

CREATE INDEX outbox_events_unpublished_idx ON meta_outbox_events USING btree (published_at, created_at);

CREATE INDEX workflow_events_entity_record_idx ON meta_workflow_events USING btree (entity, record_id, created_at);

CREATE UNIQUE INDEX workflow_runs_cron_job_run_idx ON meta_workflow_runs USING btree (cron_job_run_id);

CREATE INDEX workflow_runs_job_idx ON meta_workflow_runs USING btree (job_id, created_at);

CREATE INDEX workflow_runs_waiting_record_event_idx ON meta_workflow_runs USING btree (wait_entity, wait_record_event) WHERE (((status)::text = 'waiting'::text) AND (wait_record_event IS NOT NULL));

CREATE INDEX workflow_runs_waiting_transition_idx ON meta_workflow_runs USING btree (wait_entity, wait_action) WHERE (((status)::text = 'waiting'::text) AND (wait_action IS NOT NULL));

ALTER INDEX audit_trail_entries_entity_record_idx ATTACH PARTITION audit_trail_entries_default_entity_record_id_occurred_at_idx;

ALTER INDEX audit_trail_entries_time_idx ATTACH PARTITION audit_trail_entries_default_occurred_at_id_idx;

ALTER INDEX audit_trail_entries_parent_idx ATTACH PARTITION audit_trail_entries_default_parent_entity_parent_id_occurre_idx;

ALTER INDEX audit_trail_entries_pkey ATTACH PARTITION audit_trail_entries_default_pkey;

ALTER INDEX audit_trail_entries_seq_idx ATTACH PARTITION audit_trail_entries_default_seq_idx;

ALTER TABLE ONLY meta_cron_job_runs
    ADD CONSTRAINT cron_job_runs_job_id_fkey FOREIGN KEY (job_id) REFERENCES meta_cron_jobs(id) ON DELETE CASCADE;

ALTER TABLE ONLY meta_workflow_runs
    ADD CONSTRAINT workflow_runs_cron_job_run_id_fkey FOREIGN KEY (cron_job_run_id) REFERENCES meta_cron_job_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY meta_workflow_runs
    ADD CONSTRAINT workflow_runs_job_id_fkey FOREIGN KEY (job_id) REFERENCES meta_cron_jobs(id) ON DELETE CASCADE;

-- Partitions for the current month and the next 12; the running service keeps them up (audit.RunPartitionMaintenance).
SELECT meta_ensure_audit_partitions(now()::date, 12);
