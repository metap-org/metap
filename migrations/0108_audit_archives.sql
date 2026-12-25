-- Pieces of the audit chain that are in the storage. Each has the entries from first_seq to last_seq, and the pieces follow
-- each other without a gap. Once an old month is in them, its partition can go (audit.DropArchived).
CREATE TABLE meta_audit_archives (
    first_seq bigint NOT NULL,
    last_seq bigint NOT NULL,
    prev_hash bytea NOT NULL,
    last_hash bytea NOT NULL,
    first_at timestamp with time zone NOT NULL,
    last_at timestamp with time zone NOT NULL,
    object_key text NOT NULL,
    sha256 bytea NOT NULL,
    size bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    dropped_at timestamp with time zone,
    restored_until timestamp with time zone,
    CONSTRAINT audit_archives_range_check CHECK (last_seq >= first_seq)
);

ALTER TABLE ONLY meta_audit_archives
    ADD CONSTRAINT audit_archives_pkey PRIMARY KEY (first_seq);
