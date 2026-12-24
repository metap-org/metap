-- What waits in the outbox, by topic: jobs and audit entries are looked for all the time, and a deployment that
-- publishes no events keeps those for days. The old index had no topic, so each look read all of them.
CREATE INDEX meta_outbox_events_waiting_idx ON meta_outbox_events (topic, created_at, id) WHERE published_at IS NULL;
