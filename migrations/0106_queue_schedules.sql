-- Up to when the schedules of a service (queue.Schedule) made their jobs, in the service's own database.
CREATE TABLE meta_queue_schedules (
    kind character varying(120) NOT NULL,
    last_at timestamp with time zone NOT NULL
);

ALTER TABLE ONLY meta_queue_schedules
    ADD CONSTRAINT queue_schedules_pkey PRIMARY KEY (kind);
