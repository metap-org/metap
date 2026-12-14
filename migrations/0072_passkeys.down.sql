-- A ceremony with no user cannot exist in the older shape, and it is short lived anyway.
DELETE FROM meta_webauthn_ceremonies WHERE user_id IS NULL;
ALTER TABLE meta_webauthn_ceremonies ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE meta_webauthn_credentials DROP COLUMN passwordless;
