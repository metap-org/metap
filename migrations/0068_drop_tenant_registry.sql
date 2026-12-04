-- Roadmap 128 P4: metap keeps no tenant registry. Which database a tenant lives in, whether its
-- deletion is scheduled and which hostname it answers on belong to the tenancy service that owns the
-- tenants (tenant-manager's tm tables); a service reaches it through app.Options.Registry and
-- app.Options.Lifecycle. Nothing in this repository reads or writes these tables any more.
DROP TABLE IF EXISTS meta_tenant_hostnames;
DROP TABLE IF EXISTS meta_tenants;
