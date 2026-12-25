-- The request that asked for a job, and the record that the job is about, so that its lines in the log are found by either.
-- Empty for the jobs of a schedule and those from before.
ALTER TABLE meta_queue_jobs ADD COLUMN request_id text, ADD COLUMN traceparent text, ADD COLUMN about uuid;
