-- Roadmap 128 P3: a database holds one tenant, so its tables no longer carry tenant_id.
-- The tenant a request belongs to picks the database (pkg/tenancy); nothing inside a database names it.
-- Left alone: control.* (the registry, moving to tenant-manager), low_code_* / lowcode_* and
-- reconciler_entity_* (the low-code layer, not in use), public.*.
-- A database that already holds several tenants (a shared one) must be split first: unique keys that
-- used to be per tenant (an email, a role name, a config key) are now unique in the whole database,
-- and the migration fails on a duplicate instead of merging two tenants' rows.

-- The audit chain no longer mentions the tenant: one chain per database, re-chained here in time order.
CREATE OR REPLACE FUNCTION metadata.audit_entry_hash(prev bytea, seq bigint, id uuid, entity varchar, record uuid,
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

DO $$
DECLARE
    r record;
    n bigint := 0;
    prev bytea := '\x00'::bytea;
    h bytea;
BEGIN
    FOR r IN SELECT * FROM metadata.audit_trail_entries WHERE seq IS NOT NULL ORDER BY occurred_at, id LOOP
        n := n + 1;
        h := metadata.audit_entry_hash(prev, n, r.id, r.entity, r.record_id, r.action, r.transition_action,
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

DROP FUNCTION metadata.audit_entry_hash(bytea, bigint, uuid, uuid, varchar, uuid, varchar, varchar, uuid, text, jsonb, integer, timestamptz, varchar, uuid);

ALTER TABLE metadata.api_keys DROP COLUMN tenant_id;
ALTER TABLE metadata.attachments DROP COLUMN tenant_id;
ALTER TABLE metadata.audit_chain_heads DROP COLUMN tenant_id;
ALTER TABLE metadata.audit_trail_entries DROP COLUMN tenant_id;
ALTER TABLE metadata.cron_job_runs DROP COLUMN tenant_id;
ALTER TABLE metadata.cron_jobs DROP COLUMN tenant_id;
ALTER TABLE metadata.dashboard_configs DROP COLUMN tenant_id;
ALTER TABLE metadata.deletion_cancel_tokens DROP COLUMN tenant_id;
ALTER TABLE metadata.invitations DROP COLUMN tenant_id;
ALTER TABLE metadata.mfa_challenges DROP COLUMN tenant_id;
ALTER TABLE metadata.oauth_authorization_codes DROP COLUMN tenant_id;
ALTER TABLE metadata.oauth_clients DROP COLUMN tenant_id;
ALTER TABLE metadata.oauth_consents DROP COLUMN tenant_id;
ALTER TABLE metadata.oauth_pending_authorizations DROP COLUMN tenant_id;
ALTER TABLE metadata.oauth_refresh_tokens DROP COLUMN tenant_id;
ALTER TABLE metadata.owner_recoveries DROP COLUMN tenant_id;
ALTER TABLE metadata.policies DROP COLUMN tenant_id;
ALTER TABLE metadata.reconciler_backfill_progress DROP COLUMN tenant_id;
ALTER TABLE metadata.role_assignments DROP COLUMN tenant_id;
ALTER TABLE metadata.roles DROP COLUMN tenant_id;
ALTER TABLE metadata.sessions DROP COLUMN tenant_id;
ALTER TABLE metadata.sso_domains DROP COLUMN tenant_id;
ALTER TABLE metadata.sso_states DROP COLUMN tenant_id;
ALTER TABLE metadata.support_grants DROP COLUMN tenant_id;
ALTER TABLE metadata.support_sessions DROP COLUMN tenant_id;
ALTER TABLE metadata.tenant_auth_configs DROP COLUMN tenant_id;
ALTER TABLE metadata.tenant_configs DROP COLUMN tenant_id;
ALTER TABLE metadata.tenant_credentials DROP COLUMN tenant_id;
ALTER TABLE metadata.user_preferences DROP COLUMN tenant_id;
ALTER TABLE metadata.user_roles DROP COLUMN tenant_id;
ALTER TABLE metadata.users DROP COLUMN tenant_id;
ALTER TABLE metadata.workflow_events DROP COLUMN tenant_id;
ALTER TABLE metadata.workflow_runs DROP COLUMN tenant_id;

-- keys and indexes that named the tenant, without it
ALTER TABLE metadata.audit_chain_heads ADD COLUMN singleton boolean NOT NULL DEFAULT true PRIMARY KEY CHECK (singleton);
ALTER TABLE metadata.sso_domains ADD PRIMARY KEY (domain);
ALTER TABLE metadata.tenant_auth_configs ADD CONSTRAINT tenant_auth_configs_provider_kind_key UNIQUE (provider_kind);
ALTER TABLE metadata.tenant_configs ADD PRIMARY KEY (key);
ALTER TABLE metadata.user_preferences ADD PRIMARY KEY (user_id);
ALTER TABLE metadata.reconciler_backfill_progress ADD PRIMARY KEY (entity_name, op_id);

CREATE UNIQUE INDEX user_roles_user_role_unique ON metadata.user_roles (user_id, role);
CREATE INDEX user_roles_user_idx ON metadata.user_roles (user_id);
CREATE INDEX attachments_entity_record_idx ON metadata.attachments (entity_name, record_id);
CREATE UNIQUE INDEX users_email_unique ON metadata.users (lower(email::text)) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX users_external_subject_idx ON metadata.users (auth_provider, external_subject) WHERE external_subject IS NOT NULL;
CREATE UNIQUE INDEX users_one_owner ON metadata.users ((true)) WHERE is_owner AND deleted_at IS NULL;
CREATE INDEX workflow_events_entity_record_idx ON metadata.workflow_events (entity, record_id, created_at);
CREATE INDEX workflow_runs_job_idx ON metadata.workflow_runs (job_id, created_at);
CREATE INDEX workflow_runs_waiting_transition_idx ON metadata.workflow_runs (wait_entity, wait_action)
    WHERE status::text = 'waiting' AND wait_action IS NOT NULL;
CREATE INDEX workflow_runs_waiting_record_event_idx ON metadata.workflow_runs (wait_entity, wait_record_event)
    WHERE status::text = 'waiting' AND wait_record_event IS NOT NULL;
CREATE INDEX cron_jobs_on_transition_idx ON metadata.cron_jobs (trigger_type, enabled) WHERE trigger_type::text = 'on_transition';
CREATE INDEX cron_job_runs_created_idx ON metadata.cron_job_runs (created_at);
CREATE UNIQUE INDEX dashboard_configs_owner_idx ON metadata.dashboard_configs (owner_user_id) NULLS NOT DISTINCT;
CREATE INDEX audit_trail_entries_entity_record_idx ON metadata.audit_trail_entries (entity, record_id, occurred_at);
CREATE INDEX audit_trail_entries_parent_idx ON metadata.audit_trail_entries (parent_entity, parent_id, occurred_at);
CREATE INDEX audit_trail_entries_seq_idx ON metadata.audit_trail_entries (seq);
CREATE INDEX audit_trail_entries_time_idx ON metadata.audit_trail_entries (occurred_at DESC, id DESC);
CREATE UNIQUE INDEX role_assignments_unique ON metadata.role_assignments (user_id, role, scope_type, scope_id);
CREATE INDEX role_assignments_scope_idx ON metadata.role_assignments (scope_type, scope_id);
CREATE INDEX api_keys_member_idx ON metadata.api_keys (member_id);
CREATE UNIQUE INDEX roles_name_unique ON metadata.roles (name);
CREATE INDEX policies_entity_action_idx ON metadata.policies (entity, action);
CREATE INDEX support_grants_created_idx ON metadata.support_grants (created_at DESC);
CREATE UNIQUE INDEX owner_recoveries_one_pending ON metadata.owner_recoveries ((true)) WHERE cancelled_at IS NULL AND completed_at IS NULL;
CREATE UNIQUE INDEX tenant_credentials_name_idx ON metadata.tenant_credentials (lower(name));
