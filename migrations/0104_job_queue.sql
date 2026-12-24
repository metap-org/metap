-- Long jobs of a service (pkg/jobs/queue), for every tenant in one table of the service's own database.
CREATE TABLE meta_queue_jobs (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    kind character varying(120) NOT NULL,
    payload jsonb NOT NULL,
    status character varying(20) DEFAULT 'queued'::character varying NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    -- When a queued job may start, or when the lease of a running one ends.
    available_at timestamp with time zone DEFAULT now() NOT NULL,
    lease_token uuid,
    last_error text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    started_at timestamp with time zone,
    finished_at timestamp with time zone
);

ALTER TABLE ONLY meta_queue_jobs
    ADD CONSTRAINT queue_jobs_pkey PRIMARY KEY (id);

CREATE INDEX queue_jobs_open_idx ON meta_queue_jobs USING btree (tenant_id, available_at) WHERE ((status)::text = ANY (ARRAY['queued'::text, 'running'::text]));

CREATE INDEX queue_jobs_turn_idx ON meta_queue_jobs USING btree (tenant_id, started_at);

CREATE INDEX queue_jobs_finished_idx ON meta_queue_jobs USING btree (finished_at) WHERE (finished_at IS NOT NULL);
