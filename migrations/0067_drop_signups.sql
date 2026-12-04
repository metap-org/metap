-- Roadmap 128 P4: pending self-service signups are tenant-manager's (a workspace does not exist in any tenant
-- database until the person confirms), so they live in tenant-manager's own table, tm.tm_signups.
-- Nothing in this repository reads or writes meta_signups any more.
DROP TABLE IF EXISTS meta_signups;
