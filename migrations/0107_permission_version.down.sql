DROP TRIGGER permission_changed ON meta_roles;
DROP TRIGGER permission_changed ON meta_role_assignments;
DROP TRIGGER permission_changed ON meta_user_roles;
DROP TRIGGER permission_changed ON meta_policies;
DROP FUNCTION meta_permission_changed();
DROP TABLE meta_permission_version;
