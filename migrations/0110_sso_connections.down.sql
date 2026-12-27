-- meta_tenant_auth_configs and meta_users were not changed by the up migration, so they still hold the
-- settings and subjects from before it; changes made through connections since are lost.
ALTER TABLE meta_sso_states DROP COLUMN IF EXISTS connection_id;
ALTER TABLE meta_sso_domains DROP COLUMN IF EXISTS connection_id;
DROP TABLE IF EXISTS meta_user_identities;
DROP TABLE IF EXISTS meta_sso_connections;
