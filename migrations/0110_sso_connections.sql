-- Several single sign-on connections per database (roadmap 133 in metap-docs). A connection is one
-- identity provider; an address is routed to the connection that owns its verified domain.
CREATE TABLE meta_sso_connections (
    id uuid DEFAULT gen_random_uuid() NOT NULL PRIMARY KEY,
    name text NOT NULL,
    protocol text NOT NULL CHECK (protocol IN ('oidc', 'saml')),
    enabled boolean DEFAULT true NOT NULL,
    enforced boolean DEFAULT false NOT NULL,
    config jsonb DEFAULT '{}'::jsonb NOT NULL,
    -- Both empty: the connection is for the whole tenant. Both set: people who sign in through it get
    -- roles only inside that scope.
    scope_type text,
    scope_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT sso_connections_scope_check CHECK ((scope_type IS NULL) = (scope_id IS NULL))
);

CREATE INDEX meta_sso_connections_scope_idx ON meta_sso_connections USING btree (scope_type, scope_id);

-- The identity provider's subject a member signs in as, per connection: two providers may hand out the
-- same subject, and one person may sign in through several connections.
CREATE TABLE meta_user_identities (
    connection_id uuid NOT NULL REFERENCES meta_sso_connections (id) ON DELETE CASCADE,
    subject text NOT NULL,
    user_id uuid NOT NULL REFERENCES meta_users (id) ON DELETE CASCADE,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    PRIMARY KEY (connection_id, subject)
);

CREATE INDEX meta_user_identities_user_idx ON meta_user_identities USING btree (user_id);

-- A domain belongs to one connection. Removing the connection keeps the proof (the row stays, owned by
-- nobody) so a connection that names the domain again does not have to prove it again.
ALTER TABLE meta_sso_domains
    ADD COLUMN connection_id uuid REFERENCES meta_sso_connections (id) ON DELETE SET NULL;

CREATE INDEX meta_sso_domains_connection_idx ON meta_sso_domains USING btree (connection_id);

-- The connection a sign-in in flight is for (empty for one started before this migration).
ALTER TABLE meta_sso_states ADD COLUMN connection_id uuid;

-- The settings saved so far become one tenant-wide connection per protocol, with the same id. A SAML
-- connection made here keeps the tenant's endpoints (`tenantUrls`): the provider is registered with them.
INSERT INTO meta_sso_connections (id, name, protocol, enabled, enforced, config, created_at, updated_at)
SELECT id,
       CASE provider_kind WHEN 'oidc' THEN 'OpenID Connect' ELSE 'SAML' END,
       provider_kind,
       enabled,
       coalesce((config ->> 'enforced')::boolean, false),
       CASE provider_kind
           WHEN 'saml' THEN (config - 'emailDomains' - 'enforced') || '{"tenantUrls": true}'::jsonb
           ELSE config - 'emailDomains' - 'enforced'
       END,
       created_at,
       updated_at
FROM meta_tenant_auth_configs
WHERE provider_kind IN ('oidc', 'saml');

-- Each domain goes to the connection whose settings named it; one both named goes to OpenID Connect,
-- which is the one sign-in used when both were on.
UPDATE meta_sso_domains d SET connection_id = c.id
FROM meta_tenant_auth_configs c
WHERE c.provider_kind = 'oidc' AND c.config -> 'emailDomains' ? d.domain;

UPDATE meta_sso_domains d SET connection_id = c.id
FROM meta_tenant_auth_configs c
WHERE d.connection_id IS NULL AND c.provider_kind = 'saml' AND c.config -> 'emailDomains' ? d.domain;

-- The members a provider signed in so far keep signing in as themselves.
INSERT INTO meta_user_identities (connection_id, subject, user_id)
SELECT c.id, u.external_subject, u.id
FROM meta_users u
JOIN meta_tenant_auth_configs c ON c.provider_kind = u.auth_provider
WHERE u.external_subject IS NOT NULL AND u.deleted_at IS NULL
ON CONFLICT DO NOTHING;
