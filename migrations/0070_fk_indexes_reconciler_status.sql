-- Roadmap 129 (audit, P2): an index under each foreign key that had none, so deleting a user or an OAuth2 client
-- does not scan the referencing table, and the last tenant_id column outside an entity table goes (a database holds
-- one tenant since 0064).
CREATE INDEX IF NOT EXISTS meta_invitations_user_id_idx ON meta_invitations (user_id);
CREATE INDEX IF NOT EXISTS meta_mfa_challenges_user_id_idx ON meta_mfa_challenges (user_id);
CREATE INDEX IF NOT EXISTS meta_oauth_authorization_codes_client_id_idx ON meta_oauth_authorization_codes (client_id);
CREATE INDEX IF NOT EXISTS meta_oauth_clients_service_user_id_idx ON meta_oauth_clients (service_user_id);
CREATE INDEX IF NOT EXISTS meta_oauth_pending_authorizations_client_id_idx
    ON meta_oauth_pending_authorizations (client_id);
CREATE INDEX IF NOT EXISTS meta_oauth_refresh_tokens_replaced_by_idx ON meta_oauth_refresh_tokens (replaced_by);

-- One row per entity: keep the most recently updated row of each name, then key on the name alone.
DELETE FROM meta_reconciler_entity_status a
    USING meta_reconciler_entity_status b
    WHERE a.entity_name = b.entity_name
      AND (a.updated_at, a.tenant_id) < (b.updated_at, b.tenant_id);
ALTER TABLE meta_reconciler_entity_status DROP CONSTRAINT reconciler_entity_status_pkey;
ALTER TABLE meta_reconciler_entity_status DROP COLUMN tenant_id;
ALTER TABLE meta_reconciler_entity_status ADD CONSTRAINT reconciler_entity_status_pkey PRIMARY KEY (entity_name);
