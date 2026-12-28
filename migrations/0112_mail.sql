-- The mails to people outside of the last day (pkg/messaging/outmail), to count them against the limits and to send none
-- twice. In the service's own database, for every tenant. Rows older than a day go with the next mail.
CREATE TABLE meta_mail (
    id uuid DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id uuid NOT NULL,
    sent_to text NOT NULL,
    key text,
    attempts integer DEFAULT 1 NOT NULL,
    sent boolean DEFAULT false NOT NULL,
    asked_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT mail_once UNIQUE (tenant_id, key)
);

CREATE INDEX mail_asked_idx ON meta_mail (asked_at);
