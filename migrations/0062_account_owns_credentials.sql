-- One person, one account (roadmap 128 P2, step 2 of 3). A tenant has its own database, so a person
-- belongs to exactly one tenant and metadata.users is the account: it keeps the password, the
-- lockout counters and the revocation instant that lived on metadata.identities. A person who was a
-- member of several tenants gets one account per tenant, each with a copy of the password and of
-- the second factor; from here on they are independent (changing one does not touch the others).
--
-- Expand step: metadata.identities and users.identity_id stay (nothing reads them any more) so the
-- migration can be rolled back; step 3 drops them. Columns that held an identity id now hold the
-- account id (users.id), whatever their name: sessions, invitations, password_resets, mfa_*.

ALTER TABLE metadata.users
  ADD COLUMN password_hash  text,
  ADD COLUMN failed_logins  integer NOT NULL DEFAULT 0,
  ADD COLUMN locked_until   timestamptz;

UPDATE metadata.users u SET
  password_hash       = i.password_hash,
  failed_logins       = i.failed_logins,
  locked_until        = i.locked_until,
  -- an identity disabled platform-wide is a disabled account everywhere
  status              = CASE WHEN i.status = 'disabled' THEN 'disabled' ELSE u.status END,
  sessions_revoked_at = greatest(u.sessions_revoked_at, i.sessions_revoked_at),
  last_login_at       = coalesce(u.last_login_at, i.last_login_at)
FROM metadata.identities i
WHERE i.id = u.identity_id;

ALTER TABLE metadata.users ALTER COLUMN identity_id DROP NOT NULL;

-- The address is unique inside a tenant (it becomes unique in the database when tenant_id goes).
DROP INDEX IF EXISTS metadata.users_tenant_identity_unique;
CREATE UNIQUE INDEX users_tenant_email_unique
  ON metadata.users (tenant_id, lower(email)) WHERE deleted_at IS NULL;

-- Second factor: one copy per account of the person it belonged to.
ALTER TABLE metadata.mfa_factors DROP CONSTRAINT mfa_factors_identity_id_fkey;
ALTER TABLE metadata.mfa_recovery_codes DROP CONSTRAINT mfa_recovery_codes_identity_id_fkey;
ALTER TABLE metadata.mfa_challenges DROP CONSTRAINT mfa_challenges_identity_id_fkey;
ALTER TABLE metadata.sessions DROP CONSTRAINT sessions_identity_id_fkey;
ALTER TABLE metadata.invitations DROP CONSTRAINT invitations_identity_id_fkey;
ALTER TABLE metadata.password_resets DROP CONSTRAINT password_resets_identity_id_fkey;

INSERT INTO metadata.mfa_factors (identity_id, secret, confirmed_at, last_used_step, created_at)
SELECT u.id, f.secret, f.confirmed_at, f.last_used_step, f.created_at
FROM metadata.mfa_factors f JOIN metadata.users u ON u.identity_id = f.identity_id;
DELETE FROM metadata.mfa_factors f WHERE EXISTS (SELECT 1 FROM metadata.identities i WHERE i.id = f.identity_id);

INSERT INTO metadata.mfa_recovery_codes (identity_id, code_hash, used_at)
SELECT u.id, c.code_hash, c.used_at
FROM metadata.mfa_recovery_codes c JOIN metadata.users u ON u.identity_id = c.identity_id;
DELETE FROM metadata.mfa_recovery_codes c WHERE EXISTS (SELECT 1 FROM metadata.identities i WHERE i.id = c.identity_id);

-- Short-lived rows: a pending sign-in challenge or reset link is simply asked for again.
DELETE FROM metadata.mfa_challenges;
DELETE FROM metadata.password_resets WHERE used_at IS NULL;
UPDATE metadata.password_resets r SET identity_id = u.id FROM metadata.users u WHERE u.identity_id = r.identity_id;

UPDATE metadata.sessions SET identity_id = member_id;
UPDATE metadata.invitations SET identity_id = member_id;

ALTER TABLE metadata.mfa_factors ADD FOREIGN KEY (identity_id) REFERENCES metadata.users (id);
ALTER TABLE metadata.mfa_recovery_codes ADD FOREIGN KEY (identity_id) REFERENCES metadata.users (id);
ALTER TABLE metadata.mfa_challenges ADD FOREIGN KEY (identity_id) REFERENCES metadata.users (id);
ALTER TABLE metadata.sessions ADD FOREIGN KEY (identity_id) REFERENCES metadata.users (id);
ALTER TABLE metadata.invitations ADD FOREIGN KEY (identity_id) REFERENCES metadata.users (id);
ALTER TABLE metadata.password_resets ADD FOREIGN KEY (identity_id) REFERENCES metadata.users (id);
