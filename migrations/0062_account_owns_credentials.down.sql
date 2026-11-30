-- Back to identities. Credentials changed after 0062 ran are copied back from the most recently
-- updated account of each person; accounts created after it (no identity) get one made for them.
ALTER TABLE metadata.mfa_factors DROP CONSTRAINT mfa_factors_identity_id_fkey;
ALTER TABLE metadata.mfa_recovery_codes DROP CONSTRAINT mfa_recovery_codes_identity_id_fkey;
ALTER TABLE metadata.mfa_challenges DROP CONSTRAINT mfa_challenges_identity_id_fkey;
ALTER TABLE metadata.sessions DROP CONSTRAINT sessions_identity_id_fkey;
ALTER TABLE metadata.invitations DROP CONSTRAINT invitations_identity_id_fkey;
ALTER TABLE metadata.password_resets DROP CONSTRAINT password_resets_identity_id_fkey;

INSERT INTO metadata.identities (email, password_hash, created_at)
SELECT DISTINCT ON (lower(email)) email, password_hash, created_at
FROM metadata.users WHERE identity_id IS NULL
ORDER BY lower(email), created_at
ON CONFLICT (lower(email)) DO NOTHING;
UPDATE metadata.users u SET identity_id = i.id
FROM metadata.identities i WHERE u.identity_id IS NULL AND lower(i.email) = lower(u.email);

UPDATE metadata.identities i SET
  password_hash = s.password_hash, failed_logins = s.failed_logins, locked_until = s.locked_until
FROM (SELECT DISTINCT ON (identity_id) identity_id, password_hash, failed_logins, locked_until
      FROM metadata.users ORDER BY identity_id, updated_at DESC) s
WHERE s.identity_id = i.id;

-- One factor per person: the most recently confirmed copy.
CREATE TEMP TABLE _mfa_keep AS
SELECT DISTINCT ON (u.identity_id) u.identity_id AS ident, f.identity_id AS account
FROM metadata.mfa_factors f JOIN metadata.users u ON u.id = f.identity_id
ORDER BY u.identity_id, f.confirmed_at DESC NULLS LAST;
DELETE FROM metadata.mfa_recovery_codes c WHERE NOT EXISTS (SELECT 1 FROM _mfa_keep k WHERE k.account = c.identity_id);
DELETE FROM metadata.mfa_factors f WHERE NOT EXISTS (SELECT 1 FROM _mfa_keep k WHERE k.account = f.identity_id);
UPDATE metadata.mfa_factors f SET identity_id = k.ident FROM _mfa_keep k WHERE k.account = f.identity_id;
UPDATE metadata.mfa_recovery_codes c SET identity_id = k.ident FROM _mfa_keep k WHERE k.account = c.identity_id;

DROP TABLE _mfa_keep;

DELETE FROM metadata.mfa_challenges;
UPDATE metadata.password_resets r SET identity_id = u.identity_id FROM metadata.users u WHERE u.id = r.identity_id;
UPDATE metadata.sessions s SET identity_id = u.identity_id FROM metadata.users u WHERE u.id = s.member_id;
UPDATE metadata.invitations v SET identity_id = u.identity_id FROM metadata.users u WHERE u.id = v.member_id;

ALTER TABLE metadata.mfa_factors ADD FOREIGN KEY (identity_id) REFERENCES metadata.identities (id);
ALTER TABLE metadata.mfa_recovery_codes ADD FOREIGN KEY (identity_id) REFERENCES metadata.identities (id);
ALTER TABLE metadata.mfa_challenges ADD FOREIGN KEY (identity_id) REFERENCES metadata.identities (id);
ALTER TABLE metadata.sessions ADD FOREIGN KEY (identity_id) REFERENCES metadata.identities (id);
ALTER TABLE metadata.invitations ADD FOREIGN KEY (identity_id) REFERENCES metadata.identities (id);
ALTER TABLE metadata.password_resets ADD FOREIGN KEY (identity_id) REFERENCES metadata.identities (id);

DROP INDEX IF EXISTS metadata.users_tenant_email_unique;
ALTER TABLE metadata.users ALTER COLUMN identity_id SET NOT NULL;
CREATE UNIQUE INDEX users_tenant_identity_unique ON metadata.users (tenant_id, identity_id) WHERE deleted_at IS NULL;
ALTER TABLE metadata.users DROP COLUMN password_hash, DROP COLUMN failed_logins, DROP COLUMN locked_until;
