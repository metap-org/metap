-- Brings the empty table back (the rows are gone; the environment holds the process-wide values now).
CREATE TABLE IF NOT EXISTS meta_platform_configs (
    key text NOT NULL,
    value jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT platform_configs_pkey PRIMARY KEY (key)
);
