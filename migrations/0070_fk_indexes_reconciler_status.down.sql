-- Puts the tenant_id column back (as the nil tenant) and drops the foreign-key indexes.
ALTER TABLE meta_reconciler_entity_status DROP CONSTRAINT reconciler_entity_status_pkey;
ALTER TABLE meta_reconciler_entity_status
    ADD COLUMN tenant_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE meta_reconciler_entity_status ALTER COLUMN tenant_id DROP DEFAULT;
ALTER TABLE meta_reconciler_entity_status
    ADD CONSTRAINT reconciler_entity_status_pkey PRIMARY KEY (tenant_id, entity_name);

DROP INDEX IF EXISTS meta_oauth_refresh_tokens_replaced_by_idx;
DROP INDEX IF EXISTS meta_oauth_pending_authorizations_client_id_idx;
DROP INDEX IF EXISTS meta_oauth_clients_service_user_id_idx;
DROP INDEX IF EXISTS meta_oauth_authorization_codes_client_id_idx;
DROP INDEX IF EXISTS meta_mfa_challenges_user_id_idx;
DROP INDEX IF EXISTS meta_invitations_user_id_idx;
