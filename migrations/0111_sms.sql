-- The SMS of the last day that a service asked for (pkg/messaging/sms), to count them against its limits and to send none
-- twice. In the service's own database, for every tenant. Rows older than a day go with the next SMS.
CREATE TABLE meta_sms (
    id uuid DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id uuid NOT NULL,
    sent_to text NOT NULL,
    key text,
    attempts integer DEFAULT 1 NOT NULL,
    sent boolean DEFAULT false NOT NULL,
    asked_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT sms_once UNIQUE (tenant_id, key)
);

CREATE INDEX sms_asked_idx ON meta_sms (asked_at);
