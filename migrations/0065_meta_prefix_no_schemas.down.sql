-- Undo 0065: put every meta_* table back in its metadata (or control) schema under its old name.
CREATE SCHEMA IF NOT EXISTS metadata;
CREATE SCHEMA IF NOT EXISTS control;

-- Partitions first, while the parent still has its new name.
DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
             WHERE i.inhparent = 'public.meta_audit_trail_entries'::regclass LOOP
        EXECUTE format('ALTER TABLE public.%I RENAME TO %I', r.relname, substr(r.relname, 6));
        EXECUTE format('ALTER TABLE public.%I SET SCHEMA metadata', substr(r.relname, 6));
    END LOOP;
END $$;

ALTER TABLE public.meta_tenant_hostnames RENAME TO tenant_hostnames;
ALTER TABLE public.tenant_hostnames SET SCHEMA control;
ALTER TABLE public.meta_tenants RENAME TO tenants;
ALTER TABLE public.tenants SET SCHEMA control;
ALTER TABLE public.meta_api_keys RENAME TO api_keys;
ALTER TABLE public.api_keys SET SCHEMA metadata;
ALTER TABLE public.meta_attachments RENAME TO attachments;
ALTER TABLE public.attachments SET SCHEMA metadata;
ALTER TABLE public.meta_audit_chain_heads RENAME TO audit_chain_heads;
ALTER TABLE public.audit_chain_heads SET SCHEMA metadata;
ALTER TABLE public.meta_audit_trail_entries RENAME TO audit_trail_entries;
ALTER TABLE public.audit_trail_entries SET SCHEMA metadata;
ALTER TABLE public.meta_cron_job_runs RENAME TO cron_job_runs;
ALTER TABLE public.cron_job_runs SET SCHEMA metadata;
ALTER TABLE public.meta_cron_jobs RENAME TO cron_jobs;
ALTER TABLE public.cron_jobs SET SCHEMA metadata;
ALTER TABLE public.meta_dashboard_configs RENAME TO dashboard_configs;
ALTER TABLE public.dashboard_configs SET SCHEMA metadata;
ALTER TABLE public.meta_deletion_cancel_tokens RENAME TO deletion_cancel_tokens;
ALTER TABLE public.deletion_cancel_tokens SET SCHEMA metadata;
ALTER TABLE public.meta_invitations RENAME TO invitations;
ALTER TABLE public.invitations SET SCHEMA metadata;
ALTER TABLE public.meta_low_code_entity_drafts RENAME TO low_code_entity_drafts;
ALTER TABLE public.low_code_entity_drafts SET SCHEMA metadata;
ALTER TABLE public.meta_low_code_entity_versions RENAME TO low_code_entity_versions;
ALTER TABLE public.low_code_entity_versions SET SCHEMA metadata;
ALTER TABLE public.meta_low_code_metadata_audit_events RENAME TO low_code_metadata_audit_events;
ALTER TABLE public.low_code_metadata_audit_events SET SCHEMA metadata;
ALTER TABLE public.meta_lowcode_impersonation_sessions RENAME TO lowcode_impersonation_sessions;
ALTER TABLE public.lowcode_impersonation_sessions SET SCHEMA metadata;
ALTER TABLE public.meta_metadata_versions RENAME TO metadata_versions;
ALTER TABLE public.metadata_versions SET SCHEMA metadata;
ALTER TABLE public.meta_mfa_challenges RENAME TO mfa_challenges;
ALTER TABLE public.mfa_challenges SET SCHEMA metadata;
ALTER TABLE public.meta_mfa_factors RENAME TO mfa_factors;
ALTER TABLE public.mfa_factors SET SCHEMA metadata;
ALTER TABLE public.meta_mfa_recovery_codes RENAME TO mfa_recovery_codes;
ALTER TABLE public.mfa_recovery_codes SET SCHEMA metadata;
ALTER TABLE public.meta_oauth_authorization_codes RENAME TO oauth_authorization_codes;
ALTER TABLE public.oauth_authorization_codes SET SCHEMA metadata;
ALTER TABLE public.meta_oauth_clients RENAME TO oauth_clients;
ALTER TABLE public.oauth_clients SET SCHEMA metadata;
ALTER TABLE public.meta_oauth_consents RENAME TO oauth_consents;
ALTER TABLE public.oauth_consents SET SCHEMA metadata;
ALTER TABLE public.meta_oauth_pending_authorizations RENAME TO oauth_pending_authorizations;
ALTER TABLE public.oauth_pending_authorizations SET SCHEMA metadata;
ALTER TABLE public.meta_oauth_refresh_tokens RENAME TO oauth_refresh_tokens;
ALTER TABLE public.oauth_refresh_tokens SET SCHEMA metadata;
ALTER TABLE public.meta_outbox_events RENAME TO outbox_events;
ALTER TABLE public.outbox_events SET SCHEMA metadata;
ALTER TABLE public.meta_owner_recoveries RENAME TO owner_recoveries;
ALTER TABLE public.owner_recoveries SET SCHEMA metadata;
ALTER TABLE public.meta_password_resets RENAME TO password_resets;
ALTER TABLE public.password_resets SET SCHEMA metadata;
ALTER TABLE public.meta_platform_configs RENAME TO platform_configs;
ALTER TABLE public.platform_configs SET SCHEMA metadata;
ALTER TABLE public.meta_policies RENAME TO policies;
ALTER TABLE public.policies SET SCHEMA metadata;
ALTER TABLE public.meta_reconciler_backfill_progress RENAME TO reconciler_backfill_progress;
ALTER TABLE public.reconciler_backfill_progress SET SCHEMA metadata;
ALTER TABLE public.meta_reconciler_entity_deployments RENAME TO reconciler_entity_deployments;
ALTER TABLE public.reconciler_entity_deployments SET SCHEMA metadata;
ALTER TABLE public.meta_reconciler_entity_status RENAME TO reconciler_entity_status;
ALTER TABLE public.reconciler_entity_status SET SCHEMA metadata;
ALTER TABLE public.meta_role_assignments RENAME TO role_assignments;
ALTER TABLE public.role_assignments SET SCHEMA metadata;
ALTER TABLE public.meta_roles RENAME TO roles;
ALTER TABLE public.roles SET SCHEMA metadata;
ALTER TABLE public.meta_sessions RENAME TO sessions;
ALTER TABLE public.sessions SET SCHEMA metadata;
ALTER TABLE public.meta_signups RENAME TO signups;
ALTER TABLE public.signups SET SCHEMA metadata;
ALTER TABLE public.meta_sso_domains RENAME TO sso_domains;
ALTER TABLE public.sso_domains SET SCHEMA metadata;
ALTER TABLE public.meta_sso_states RENAME TO sso_states;
ALTER TABLE public.sso_states SET SCHEMA metadata;
ALTER TABLE public.meta_support_grants RENAME TO support_grants;
ALTER TABLE public.support_grants SET SCHEMA metadata;
ALTER TABLE public.meta_support_sessions RENAME TO support_sessions;
ALTER TABLE public.support_sessions SET SCHEMA metadata;
ALTER TABLE public.meta_tenant_auth_configs RENAME TO tenant_auth_configs;
ALTER TABLE public.tenant_auth_configs SET SCHEMA metadata;
ALTER TABLE public.meta_tenant_configs RENAME TO tenant_configs;
ALTER TABLE public.tenant_configs SET SCHEMA metadata;
ALTER TABLE public.meta_tenant_credentials RENAME TO tenant_credentials;
ALTER TABLE public.tenant_credentials SET SCHEMA metadata;
ALTER TABLE public.meta_tenant_secrets RENAME TO tenant_secrets;
ALTER TABLE public.tenant_secrets SET SCHEMA metadata;
ALTER TABLE public.meta_user_preferences RENAME TO user_preferences;
ALTER TABLE public.user_preferences SET SCHEMA metadata;
ALTER TABLE public.meta_user_roles RENAME TO user_roles;
ALTER TABLE public.user_roles SET SCHEMA metadata;
ALTER TABLE public.meta_users RENAME TO users;
ALTER TABLE public.users SET SCHEMA metadata;
ALTER TABLE public.meta_workflow_events RENAME TO workflow_events;
ALTER TABLE public.workflow_events SET SCHEMA metadata;
ALTER TABLE public.meta_workflow_runs RENAME TO workflow_runs;
ALTER TABLE public.workflow_runs SET SCHEMA metadata;



ALTER TABLE IF EXISTS public.metap_product_migrations SET SCHEMA metadata;

-- The functions, back under the metadata schema.
CREATE OR REPLACE FUNCTION metadata.ensure_audit_partitions(from_month date, months_ahead integer)
 RETURNS integer
 LANGUAGE plpgsql
AS $function$
DECLARE
    m date := date_trunc('month', from_month)::date;
    last_month date := (date_trunc('month', now() AT TIME ZONE 'UTC') + make_interval(months => months_ahead))::date;
    part text;
    created integer := 0;
BEGIN
    WHILE m <= last_month LOOP
        part := 'audit_trail_entries_' || to_char(m, 'YYYYMM');
        IF to_regclass('metadata.' || part) IS NULL THEN
            EXECUTE format('CREATE TABLE metadata.%I (LIKE metadata.audit_trail_entries INCLUDING DEFAULTS)', part);
            EXECUTE format(
                'WITH moved AS (DELETE FROM metadata.audit_trail_entries_default
                   WHERE occurred_at >= %L::timestamptz AND occurred_at < %L::timestamptz RETURNING *)
                 INSERT INTO metadata.%I SELECT * FROM moved',
                m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC', part);
            EXECUTE format(
                'ALTER TABLE metadata.audit_trail_entries ATTACH PARTITION metadata.%I
                   FOR VALUES FROM (%L) TO (%L)',
                part, m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC');
            created := created + 1;
        END IF;
        m := (m + interval '1 month')::date;
    END LOOP;
    RETURN created;
END;
$function$
;
CREATE OR REPLACE FUNCTION metadata.audit_entry_hash(prev bytea, seq bigint, id uuid, entity character varying, record uuid, action character varying, transition character varying, actor uuid, reason text, diff jsonb, version integer, occurred timestamp with time zone, parent_entity character varying, parent_id uuid)
 RETURNS bytea
 LANGUAGE sql
 IMMUTABLE
AS $function$
    SELECT sha256(
        coalesce(prev, '\x00'::bytea) ||
        convert_to(concat_ws(E'\x1f',
            seq::text, id::text, entity, record::text, action,
            coalesce(transition, ''), coalesce(actor::text, ''), coalesce(reason, ''),
            diff::text, coalesce(version::text, ''),
            to_char(occurred AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US'),
            coalesce(parent_entity, ''), coalesce(parent_id::text, '')), 'UTF8'))
$function$
;
DROP FUNCTION public.meta_audit_entry_hash(bytea, bigint, uuid, varchar, uuid, varchar, varchar, uuid, text, jsonb, integer, timestamptz, varchar, uuid);
DROP FUNCTION public.meta_ensure_audit_partitions(date, integer);
DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET search_path = public, metadata, control', current_database()); END $$;
