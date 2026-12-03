-- Roadmap 128 P4: a tenant's database holds a tenant's own data, not another layer's bookkeeping.
-- The low-code layer (drafts, versions, its audit events, impersonation sessions) and the reconciler's fleet queue
-- (reconciler_entity_deployments) belong to ../metap-lowcode, which is not in use and ships its own tables when it is.
-- Nothing in this repository reads or writes them.
DROP TABLE IF EXISTS meta_low_code_entity_drafts;
DROP TABLE IF EXISTS meta_low_code_entity_versions;
DROP TABLE IF EXISTS meta_low_code_metadata_audit_events;
DROP TABLE IF EXISTS meta_lowcode_impersonation_sessions;
DROP TABLE IF EXISTS meta_reconciler_entity_deployments;
