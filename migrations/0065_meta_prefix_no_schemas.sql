-- Roadmap 128: no `metadata` or `control` schema. Every platform table becomes public.meta_<name>, resolved through the
-- connection's search_path like any other table, so one database can hold a tenant per schema (each schema carries its own
-- meta_* tables) as well as one tenant per database. Index and constraint names are kept; partitions of the audit trail follow.
-- Written for a database that still has both schemas (what 0000-0064 build); a schema provisioned later gets the tables from a
-- baseline, not from replaying this.

ALTER TABLE control.tenant_hostnames SET SCHEMA public;
ALTER TABLE public.tenant_hostnames RENAME TO meta_tenant_hostnames;
ALTER TABLE control.tenants SET SCHEMA public;
ALTER TABLE public.tenants RENAME TO meta_tenants;
ALTER TABLE metadata.api_keys SET SCHEMA public;
ALTER TABLE public.api_keys RENAME TO meta_api_keys;
ALTER TABLE metadata.attachments SET SCHEMA public;
ALTER TABLE public.attachments RENAME TO meta_attachments;
ALTER TABLE metadata.audit_chain_heads SET SCHEMA public;
ALTER TABLE public.audit_chain_heads RENAME TO meta_audit_chain_heads;
ALTER TABLE metadata.audit_trail_entries SET SCHEMA public;
ALTER TABLE public.audit_trail_entries RENAME TO meta_audit_trail_entries;
ALTER TABLE metadata.cron_job_runs SET SCHEMA public;
ALTER TABLE public.cron_job_runs RENAME TO meta_cron_job_runs;
ALTER TABLE metadata.cron_jobs SET SCHEMA public;
ALTER TABLE public.cron_jobs RENAME TO meta_cron_jobs;
ALTER TABLE metadata.dashboard_configs SET SCHEMA public;
ALTER TABLE public.dashboard_configs RENAME TO meta_dashboard_configs;
ALTER TABLE metadata.deletion_cancel_tokens SET SCHEMA public;
ALTER TABLE public.deletion_cancel_tokens RENAME TO meta_deletion_cancel_tokens;
ALTER TABLE metadata.invitations SET SCHEMA public;
ALTER TABLE public.invitations RENAME TO meta_invitations;
ALTER TABLE metadata.low_code_entity_drafts SET SCHEMA public;
ALTER TABLE public.low_code_entity_drafts RENAME TO meta_low_code_entity_drafts;
ALTER TABLE metadata.low_code_entity_versions SET SCHEMA public;
ALTER TABLE public.low_code_entity_versions RENAME TO meta_low_code_entity_versions;
ALTER TABLE metadata.low_code_metadata_audit_events SET SCHEMA public;
ALTER TABLE public.low_code_metadata_audit_events RENAME TO meta_low_code_metadata_audit_events;
ALTER TABLE metadata.lowcode_impersonation_sessions SET SCHEMA public;
ALTER TABLE public.lowcode_impersonation_sessions RENAME TO meta_lowcode_impersonation_sessions;
ALTER TABLE metadata.metadata_versions SET SCHEMA public;
ALTER TABLE public.metadata_versions RENAME TO meta_metadata_versions;
ALTER TABLE metadata.mfa_challenges SET SCHEMA public;
ALTER TABLE public.mfa_challenges RENAME TO meta_mfa_challenges;
ALTER TABLE metadata.mfa_factors SET SCHEMA public;
ALTER TABLE public.mfa_factors RENAME TO meta_mfa_factors;
ALTER TABLE metadata.mfa_recovery_codes SET SCHEMA public;
ALTER TABLE public.mfa_recovery_codes RENAME TO meta_mfa_recovery_codes;
ALTER TABLE metadata.oauth_authorization_codes SET SCHEMA public;
ALTER TABLE public.oauth_authorization_codes RENAME TO meta_oauth_authorization_codes;
ALTER TABLE metadata.oauth_clients SET SCHEMA public;
ALTER TABLE public.oauth_clients RENAME TO meta_oauth_clients;
ALTER TABLE metadata.oauth_consents SET SCHEMA public;
ALTER TABLE public.oauth_consents RENAME TO meta_oauth_consents;
ALTER TABLE metadata.oauth_pending_authorizations SET SCHEMA public;
ALTER TABLE public.oauth_pending_authorizations RENAME TO meta_oauth_pending_authorizations;
ALTER TABLE metadata.oauth_refresh_tokens SET SCHEMA public;
ALTER TABLE public.oauth_refresh_tokens RENAME TO meta_oauth_refresh_tokens;
ALTER TABLE metadata.outbox_events SET SCHEMA public;
ALTER TABLE public.outbox_events RENAME TO meta_outbox_events;
ALTER TABLE metadata.owner_recoveries SET SCHEMA public;
ALTER TABLE public.owner_recoveries RENAME TO meta_owner_recoveries;
ALTER TABLE metadata.password_resets SET SCHEMA public;
ALTER TABLE public.password_resets RENAME TO meta_password_resets;
ALTER TABLE metadata.platform_configs SET SCHEMA public;
ALTER TABLE public.platform_configs RENAME TO meta_platform_configs;
ALTER TABLE metadata.policies SET SCHEMA public;
ALTER TABLE public.policies RENAME TO meta_policies;
ALTER TABLE metadata.reconciler_backfill_progress SET SCHEMA public;
ALTER TABLE public.reconciler_backfill_progress RENAME TO meta_reconciler_backfill_progress;
ALTER TABLE metadata.reconciler_entity_deployments SET SCHEMA public;
ALTER TABLE public.reconciler_entity_deployments RENAME TO meta_reconciler_entity_deployments;
ALTER TABLE metadata.reconciler_entity_status SET SCHEMA public;
ALTER TABLE public.reconciler_entity_status RENAME TO meta_reconciler_entity_status;
ALTER TABLE metadata.role_assignments SET SCHEMA public;
ALTER TABLE public.role_assignments RENAME TO meta_role_assignments;
ALTER TABLE metadata.roles SET SCHEMA public;
ALTER TABLE public.roles RENAME TO meta_roles;
ALTER TABLE metadata.sessions SET SCHEMA public;
ALTER TABLE public.sessions RENAME TO meta_sessions;
ALTER TABLE metadata.signups SET SCHEMA public;
ALTER TABLE public.signups RENAME TO meta_signups;
ALTER TABLE metadata.sso_domains SET SCHEMA public;
ALTER TABLE public.sso_domains RENAME TO meta_sso_domains;
ALTER TABLE metadata.sso_states SET SCHEMA public;
ALTER TABLE public.sso_states RENAME TO meta_sso_states;
ALTER TABLE metadata.support_grants SET SCHEMA public;
ALTER TABLE public.support_grants RENAME TO meta_support_grants;
ALTER TABLE metadata.support_sessions SET SCHEMA public;
ALTER TABLE public.support_sessions RENAME TO meta_support_sessions;
ALTER TABLE metadata.tenant_auth_configs SET SCHEMA public;
ALTER TABLE public.tenant_auth_configs RENAME TO meta_tenant_auth_configs;
ALTER TABLE metadata.tenant_configs SET SCHEMA public;
ALTER TABLE public.tenant_configs RENAME TO meta_tenant_configs;
ALTER TABLE metadata.tenant_credentials SET SCHEMA public;
ALTER TABLE public.tenant_credentials RENAME TO meta_tenant_credentials;
ALTER TABLE metadata.tenant_secrets SET SCHEMA public;
ALTER TABLE public.tenant_secrets RENAME TO meta_tenant_secrets;
ALTER TABLE metadata.user_preferences SET SCHEMA public;
ALTER TABLE public.user_preferences RENAME TO meta_user_preferences;
ALTER TABLE metadata.user_roles SET SCHEMA public;
ALTER TABLE public.user_roles RENAME TO meta_user_roles;
ALTER TABLE metadata.users SET SCHEMA public;
ALTER TABLE public.users RENAME TO meta_users;
ALTER TABLE metadata.workflow_events SET SCHEMA public;
ALTER TABLE public.workflow_events RENAME TO meta_workflow_events;
ALTER TABLE metadata.workflow_runs SET SCHEMA public;
ALTER TABLE public.workflow_runs RENAME TO meta_workflow_runs;

-- Audit partitions: every child of the audit trail moves and is renamed with it.
DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
             JOIN pg_namespace n ON n.oid = c.relnamespace
             WHERE i.inhparent = 'public.meta_audit_trail_entries'::regclass AND n.nspname = 'metadata' LOOP
        EXECUTE format('ALTER TABLE metadata.%I SET SCHEMA public', r.relname);
        EXECUTE format('ALTER TABLE public.%I RENAME TO %I', r.relname, 'meta_' || r.relname);
    END LOOP;
END $$;

DROP TABLE IF EXISTS metadata._sqlx_migrations;
-- The product migration ledger (created by the migrate CLI, not by a migration) is already prefixed.
ALTER TABLE IF EXISTS metadata.metap_product_migrations SET SCHEMA public;

-- The hash and the partition maker, under their new names (the partition maker no longer names a schema).
CREATE FUNCTION public.meta_audit_entry_hash(prev bytea, seq bigint, id uuid, entity varchar, record uuid,
    action varchar, transition varchar, actor uuid, reason text, diff jsonb, version integer, occurred timestamptz,
    parent_entity varchar, parent_id uuid) RETURNS bytea LANGUAGE sql IMMUTABLE AS $$
    SELECT sha256(
        coalesce(prev, '\x00'::bytea) ||
        convert_to(concat_ws(E'\x1f',
            seq::text, id::text, entity, record::text, action,
            coalesce(transition, ''), coalesce(actor::text, ''), coalesce(reason, ''),
            diff::text, coalesce(version::text, ''),
            to_char(occurred AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US'),
            coalesce(parent_entity, ''), coalesce(parent_id::text, '')), 'UTF8'))
$$;
DROP FUNCTION metadata.audit_entry_hash(bytea, bigint, uuid, varchar, uuid, varchar, varchar, uuid, text, jsonb, integer, timestamptz, varchar, uuid);

CREATE FUNCTION public.meta_ensure_audit_partitions(from_month date, months_ahead integer) RETURNS integer LANGUAGE plpgsql AS $$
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
DROP FUNCTION metadata.ensure_audit_partitions(date, integer);

-- The old default (public, metadata, control) is the connection's own search_path now.
DO $$ BEGIN EXECUTE format('ALTER DATABASE %I RESET search_path', current_database()); END $$;
DROP SCHEMA metadata;
DROP SCHEMA control;

