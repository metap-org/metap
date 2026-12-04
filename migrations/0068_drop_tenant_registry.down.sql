-- Brings the empty registry tables back (the rows are gone; the tenancy service owns the data now).
CREATE TABLE IF NOT EXISTS meta_tenants (
    id uuid NOT NULL,
    tier text NOT NULL,
    strategy text NOT NULL,
    schema_name text,
    dsn_secret_ref text,
    status text NOT NULL,
    trial_expires_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    product text,
    name character varying(200),
    deletion_requested_at timestamp with time zone,
    deletion_effective_at timestamp with time zone,
    CONSTRAINT tenants_pkey PRIMARY KEY (id)
);
CREATE INDEX IF NOT EXISTS tenants_deletion_due_idx ON meta_tenants USING btree (deletion_effective_at)
    WHERE ((deletion_effective_at IS NOT NULL) AND (status <> 'deleted'::text));

CREATE TABLE IF NOT EXISTS meta_tenant_hostnames (
    hostname text NOT NULL,
    tenant_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tenant_hostnames_pkey PRIMARY KEY (hostname),
    CONSTRAINT tenant_hostnames_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES meta_tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS tenant_hostnames_tenant_id_idx ON meta_tenant_hostnames USING btree (tenant_id);
