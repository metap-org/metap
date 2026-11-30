-- Rebuilds one identity per distinct address from the accounts (password of the most recently
-- updated one) and points every account at it. Credentials stay on the accounts as well.
ALTER INDEX metadata.password_resets_user_created_idx RENAME TO password_resets_identity_created_idx;
ALTER INDEX metadata.sessions_user_idx RENAME TO sessions_identity_idx;
ALTER TABLE metadata.password_resets RENAME COLUMN user_id TO identity_id;
ALTER TABLE metadata.invitations RENAME COLUMN user_id TO identity_id;
ALTER TABLE metadata.sessions RENAME COLUMN user_id TO identity_id;
ALTER TABLE metadata.mfa_challenges RENAME COLUMN user_id TO identity_id;
ALTER TABLE metadata.mfa_recovery_codes RENAME COLUMN user_id TO identity_id;
ALTER TABLE metadata.mfa_factors RENAME COLUMN user_id TO identity_id;

CREATE TABLE metadata.identities (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email               varchar(320) NOT NULL,
  password_hash       text,
  status              text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
  failed_logins       integer NOT NULL DEFAULT 0,
  locked_until        timestamptz,
  sessions_revoked_at timestamptz,
  last_login_at       timestamptz,
  last_tenant_id      uuid,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX identities_email_unique ON metadata.identities (lower(email));
INSERT INTO metadata.identities (email, password_hash, created_at)
SELECT DISTINCT ON (lower(email)) email, password_hash, created_at
FROM metadata.users ORDER BY lower(email), updated_at DESC;
ALTER TABLE metadata.users ADD COLUMN identity_id uuid REFERENCES metadata.identities (id);
UPDATE metadata.users u SET identity_id = i.id FROM metadata.identities i WHERE lower(i.email) = lower(u.email);
CREATE INDEX users_identity_idx ON metadata.users (identity_id);
