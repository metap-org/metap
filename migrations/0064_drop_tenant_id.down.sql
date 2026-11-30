-- Brings tenant_id back, every row under the nil tenant (a database held one tenant). Best effort: a database that
-- was several tenants before 0064 is not restored to that.

DROP INDEX metadata.user_roles_user_role_unique, metadata.user_roles_user_idx, metadata.attachments_entity_record_idx,
    metadata.users_email_unique, metadata.users_external_subject_idx, metadata.users_one_owner,
    metadata.workflow_events_entity_record_idx, metadata.workflow_runs_job_idx, metadata.workflow_runs_waiting_transition_idx,
    metadata.workflow_runs_waiting_record_event_idx, metadata.cron_jobs_on_transition_idx, metadata.cron_job_runs_created_idx,
    metadata.dashboard_configs_owner_idx, metadata.audit_trail_entries_entity_record_idx, metadata.audit_trail_entries_parent_idx,
    metadata.audit_trail_entries_seq_idx, metadata.audit_trail_entries_time_idx, metadata.role_assignments_unique,
    metadata.role_assignments_scope_idx, metadata.api_keys_member_idx, metadata.roles_name_unique, metadata.policies_entity_action_idx,
    metadata.support_grants_created_idx, metadata.owner_recoveries_one_pending, metadata.tenant_credentials_name_idx;
ALTER TABLE metadata.audit_chain_heads DROP CONSTRAINT audit_chain_heads_pkey, DROP COLUMN singleton;
ALTER TABLE metadata.sso_domains DROP CONSTRAINT sso_domains_pkey;
ALTER TABLE metadata.tenant_auth_configs DROP CONSTRAINT tenant_auth_configs_provider_kind_key;
ALTER TABLE metadata.tenant_configs DROP CONSTRAINT tenant_configs_pkey;
ALTER TABLE metadata.user_preferences DROP CONSTRAINT user_preferences_pkey;
ALTER TABLE metadata.reconciler_backfill_progress DROP CONSTRAINT reconciler_backfill_progress_pkey;

ALTER TABLE metadata.api_keys ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.attachments ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.audit_chain_heads ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.audit_trail_entries ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.cron_job_runs ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.cron_jobs ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.dashboard_configs ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.deletion_cancel_tokens ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.invitations ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.mfa_challenges ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.oauth_authorization_codes ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.oauth_clients ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.oauth_consents ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.oauth_pending_authorizations ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.oauth_refresh_tokens ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.owner_recoveries ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.policies ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.reconciler_backfill_progress ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.role_assignments ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.roles ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.sessions ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.sso_domains ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.sso_states ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.support_grants ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.support_sessions ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.tenant_auth_configs ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.tenant_configs ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.tenant_credentials ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.user_preferences ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.user_roles ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.users ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.workflow_events ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE metadata.workflow_runs ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';

ALTER TABLE metadata.audit_chain_heads ADD PRIMARY KEY (tenant_id);
ALTER TABLE metadata.sso_domains ADD PRIMARY KEY (tenant_id, domain);
ALTER TABLE metadata.tenant_auth_configs ADD CONSTRAINT tenant_auth_configs_tenant_id_provider_kind_key UNIQUE (tenant_id, provider_kind);
ALTER TABLE metadata.tenant_configs ADD PRIMARY KEY (tenant_id, key);
ALTER TABLE metadata.user_preferences ADD PRIMARY KEY (tenant_id, user_id);
ALTER TABLE metadata.reconciler_backfill_progress ADD PRIMARY KEY (tenant_id, entity_name, op_id);

CREATE UNIQUE INDEX user_roles_tenant_user_role_unique ON metadata.user_roles (tenant_id, user_id, role);
CREATE INDEX user_roles_tenant_user_idx ON metadata.user_roles (tenant_id, user_id);
CREATE INDEX attachments_tenant_entity_record_idx ON metadata.attachments (tenant_id, entity_name, record_id);
CREATE UNIQUE INDEX users_tenant_email_unique ON metadata.users (tenant_id, lower(email::text)) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX users_tenant_external_subject_idx ON metadata.users (tenant_id, auth_provider, external_subject) WHERE external_subject IS NOT NULL;
CREATE UNIQUE INDEX users_one_owner_per_tenant ON metadata.users (tenant_id) WHERE is_owner AND deleted_at IS NULL;
CREATE INDEX users_tenant_idx ON metadata.users (tenant_id);
CREATE INDEX workflow_events_tenant_entity_record_idx ON metadata.workflow_events (tenant_id, entity, record_id, created_at);
CREATE INDEX workflow_runs_tenant_job_idx ON metadata.workflow_runs (tenant_id, job_id, created_at);
CREATE INDEX workflow_runs_waiting_transition_idx ON metadata.workflow_runs (tenant_id, wait_entity, wait_action)
    WHERE status::text = 'waiting' AND wait_action IS NOT NULL;
CREATE INDEX workflow_runs_waiting_record_event_idx ON metadata.workflow_runs (tenant_id, wait_entity, wait_record_event)
    WHERE status::text = 'waiting' AND wait_record_event IS NOT NULL;
CREATE INDEX cron_jobs_tenant_idx ON metadata.cron_jobs (tenant_id);
CREATE INDEX cron_jobs_on_transition_idx ON metadata.cron_jobs (tenant_id, trigger_type, enabled) WHERE trigger_type::text = 'on_transition';
CREATE INDEX cron_job_runs_tenant_idx ON metadata.cron_job_runs (tenant_id, created_at);
CREATE INDEX tenant_auth_configs_tenant_id_idx ON metadata.tenant_auth_configs (tenant_id) WHERE enabled;
CREATE UNIQUE INDEX dashboard_configs_tenant_owner_idx ON metadata.dashboard_configs (tenant_id, owner_user_id) NULLS NOT DISTINCT;
CREATE INDEX oauth_clients_tenant_id_idx ON metadata.oauth_clients (tenant_id) WHERE revoked_at IS NULL;
CREATE INDEX audit_trail_entries_tenant_entity_record_idx ON metadata.audit_trail_entries (tenant_id, entity, record_id, occurred_at);
CREATE INDEX audit_trail_entries_tenant_parent_idx ON metadata.audit_trail_entries (tenant_id, parent_entity, parent_id, occurred_at);
CREATE INDEX audit_trail_entries_tenant_seq_idx ON metadata.audit_trail_entries (tenant_id, seq);
CREATE INDEX audit_trail_entries_tenant_time_idx ON metadata.audit_trail_entries (tenant_id, occurred_at DESC, id DESC);
CREATE UNIQUE INDEX role_assignments_unique ON metadata.role_assignments (tenant_id, user_id, role, scope_type, scope_id);
CREATE INDEX role_assignments_scope_idx ON metadata.role_assignments (tenant_id, scope_type, scope_id);
CREATE INDEX api_keys_member_idx ON metadata.api_keys (tenant_id, member_id);
CREATE UNIQUE INDEX roles_tenant_name_unique ON metadata.roles (tenant_id, name);
CREATE INDEX policies_tenant_entity_action_idx ON metadata.policies (tenant_id, entity, action);
CREATE INDEX support_grants_tenant_idx ON metadata.support_grants (tenant_id, created_at DESC);
CREATE UNIQUE INDEX owner_recoveries_one_pending ON metadata.owner_recoveries (tenant_id) WHERE cancelled_at IS NULL AND completed_at IS NULL;
CREATE UNIQUE INDEX tenant_credentials_name_idx ON metadata.tenant_credentials (tenant_id, lower(name));
CREATE INDEX deletion_cancel_tokens_tenant_idx ON metadata.deletion_cancel_tokens (tenant_id);

-- the chain, hashed the old way again (the tenant is part of the hash)
CREATE OR REPLACE FUNCTION metadata.audit_entry_hash(prev bytea, seq bigint, tenant uuid, id uuid, entity varchar, record uuid,
    action varchar, transition varchar, actor uuid, reason text, diff jsonb, version integer, occurred timestamptz,
    parent_entity varchar, parent_id uuid) RETURNS bytea LANGUAGE sql IMMUTABLE AS $$
    SELECT sha256(
        coalesce(prev, '\x00'::bytea) ||
        convert_to(concat_ws(E'\x1f',
            seq::text, tenant::text, id::text, entity, record::text, action,
            coalesce(transition, ''), coalesce(actor::text, ''), coalesce(reason, ''),
            diff::text, coalesce(version::text, ''),
            to_char(occurred AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US'),
            coalesce(parent_entity, ''), coalesce(parent_id::text, '')), 'UTF8'))
$$;

DO $$
DECLARE
    r record;
    n bigint := 0;
    prev bytea := '\x00'::bytea;
    h bytea;
BEGIN
    FOR r IN SELECT * FROM metadata.audit_trail_entries WHERE seq IS NOT NULL ORDER BY occurred_at, id LOOP
        n := n + 1;
        h := metadata.audit_entry_hash(prev, n, r.tenant_id, r.id, r.entity, r.record_id, r.action, r.transition_action,
                                       r.actor_user_id, r.reason, r.diff, r.version_after, r.occurred_at,
                                       r.parent_entity, r.parent_id);
        UPDATE metadata.audit_trail_entries SET seq = n, prev_hash = prev, hash = h WHERE id = r.id AND occurred_at = r.occurred_at;
        prev := h;
    END LOOP;
    DELETE FROM metadata.audit_chain_heads;
    IF n > 0 THEN
        INSERT INTO metadata.audit_chain_heads (tenant_id, seq, hash) VALUES ('00000000-0000-0000-0000-000000000000', n, prev);
    END IF;
END $$;

DROP FUNCTION metadata.audit_entry_hash(bytea, bigint, uuid, varchar, uuid, varchar, varchar, uuid, text, jsonb, integer, timestamptz, varchar, uuid);
