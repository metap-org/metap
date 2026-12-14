-- Roadmap 131 (passwordless sign-in with passkeys, PR 1).
--
-- passwordless marks a credential registered through the passkey flow (resident key and user verification
-- required, and the authenticator reported user verification): only those may sign a person in without a
-- password. Keys registered before this migration stay false, so they remain a second factor only.
-- A discoverable sign-in begins before anyone is known, so a ceremony may have no user yet; its id is what
-- the client hands back.

ALTER TABLE meta_webauthn_credentials ADD COLUMN passwordless boolean DEFAULT false NOT NULL;
ALTER TABLE meta_webauthn_ceremonies ALTER COLUMN user_id DROP NOT NULL;
