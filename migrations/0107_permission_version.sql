-- A number that goes up with every change of a role, a grant or a policy, in the transaction of that change, however it
-- is made. A process that keeps them in memory reads it with the session of each request (PERMISSION_CHANGES_AT_ONCE)
-- and so knows when what it keeps is old.
CREATE TABLE meta_permission_version (
    one_row boolean DEFAULT true NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    CONSTRAINT permission_version_one_row CHECK (one_row)
);

ALTER TABLE ONLY meta_permission_version
    ADD CONSTRAINT permission_version_pkey PRIMARY KEY (one_row);

INSERT INTO meta_permission_version DEFAULT VALUES;

CREATE FUNCTION meta_permission_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    EXECUTE format('UPDATE %I.meta_permission_version SET version = version + 1', TG_TABLE_SCHEMA);
    RETURN NULL;
END
$$;

CREATE TRIGGER permission_changed AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON meta_policies
    FOR EACH STATEMENT EXECUTE FUNCTION meta_permission_changed();
CREATE TRIGGER permission_changed AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON meta_user_roles
    FOR EACH STATEMENT EXECUTE FUNCTION meta_permission_changed();
CREATE TRIGGER permission_changed AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON meta_role_assignments
    FOR EACH STATEMENT EXECUTE FUNCTION meta_permission_changed();
CREATE TRIGGER permission_changed AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON meta_roles
    FOR EACH STATEMENT EXECUTE FUNCTION meta_permission_changed();
