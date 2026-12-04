-- Roadmap 128 P4: a database holds one tenant, so a "platform" tier stored in it was just a second
-- per-database tier. What is the same for every tenant (rate limits, the absolute session cap) is the
-- operator's, set through the environment (RATE_LIMIT_PER_MS, RATE_LIMIT_BURST, AUTH_RATE_LIMIT_PER_MS,
-- AUTH_RATE_LIMIT_BURST, AUTH_SESSION_ABSOLUTE_MAX_SECONDS); a tenant's own values stay in
-- meta_tenant_configs. Rows here that nothing reads any more are dropped with the table.
DROP TABLE IF EXISTS meta_platform_configs;
