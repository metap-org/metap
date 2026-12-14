DROP TABLE IF EXISTS meta_cron_job_runs, meta_cron_jobs, meta_workflow_runs, meta_workflow_events, meta_outbox_events, meta_audit_trail_entries_default, meta_audit_trail_entries, meta_audit_chain_heads CASCADE;
DROP FUNCTION IF EXISTS meta_ensure_audit_partitions(date, integer);
DROP FUNCTION IF EXISTS meta_audit_entry_hash(bytea, bigint, uuid, character varying, uuid, character varying, character varying, uuid, text, jsonb, integer, timestamp with time zone, character varying, uuid);
