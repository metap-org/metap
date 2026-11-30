-- One account per tenant (roadmap 128 P2, step 3 of 3): the shared identity is gone. Nothing has
-- read metadata.identities or users.identity_id since 0062; the columns that held an account id
-- under the name identity_id are called user_id now.
ALTER TABLE metadata.users DROP COLUMN identity_id;
DROP TABLE metadata.identities;

ALTER TABLE metadata.mfa_factors RENAME COLUMN identity_id TO user_id;
ALTER TABLE metadata.mfa_recovery_codes RENAME COLUMN identity_id TO user_id;
ALTER TABLE metadata.mfa_challenges RENAME COLUMN identity_id TO user_id;
ALTER TABLE metadata.sessions RENAME COLUMN identity_id TO user_id;
ALTER TABLE metadata.invitations RENAME COLUMN identity_id TO user_id;
ALTER TABLE metadata.password_resets RENAME COLUMN identity_id TO user_id;
ALTER INDEX metadata.sessions_identity_idx RENAME TO sessions_user_idx;
ALTER INDEX metadata.password_resets_identity_created_idx RENAME TO password_resets_user_created_idx;
