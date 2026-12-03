CREATE TABLE IF NOT EXISTS meta_signups (
    token_hash bytea NOT NULL,
    email character varying(320) NOT NULL,
    tenant_name character varying(200) NOT NULL,
    display_name character varying(200),
    password_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT signups_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX IF NOT EXISTS signups_email_idx ON meta_signups USING btree (lower((email)::text), created_at);
