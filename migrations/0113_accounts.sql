-- Signing in with an account that is not this database's own: the accounts service of the deployment, or a provider such as
-- Google (pkg/auth/sso Provider). The subject finds the person, never the address, which can change.
CREATE TABLE meta_user_providers (
    provider text NOT NULL,
    subject text NOT NULL,
    user_id uuid NOT NULL REFERENCES meta_users (id) ON DELETE CASCADE,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    PRIMARY KEY (provider, subject)
);

CREATE INDEX meta_user_providers_user_idx ON meta_user_providers (user_id);

-- What an OpenID Connect client asked to find in its id_token again.
ALTER TABLE meta_oauth_authorization_codes ADD COLUMN nonce text;
