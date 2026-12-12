-- Puts the wrong-code counter and the lock back on the TOTP row and drops the WebAuthn tables. Keys registered since
-- 0071 are lost (the down migration is for a rollback before they are relied on); the guard of an account with no TOTP
-- row has nowhere to go and is dropped.
DROP TABLE meta_webauthn_ceremonies;
DROP TABLE meta_webauthn_credentials;

ALTER TABLE meta_mfa_factors
    ADD COLUMN failed_attempts integer DEFAULT 0 NOT NULL,
    ADD COLUMN locked_until timestamp with time zone;
UPDATE meta_mfa_factors f
    SET failed_attempts = g.failed_attempts, locked_until = g.locked_until
    FROM meta_mfa_guard g WHERE g.user_id = f.user_id;
DROP TABLE meta_mfa_guard;
