-- How a session was opened: password, password_code, password_key, passkey, sso or invitation. NULL for
-- sessions created before this migration. Shown in the caller's session list and written to the audit
-- trail with the sign-in.
ALTER TABLE meta_sessions ADD COLUMN sign_in_method character varying(24);
