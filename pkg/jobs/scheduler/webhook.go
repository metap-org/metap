// "webhook" targets — calls an external URL, injecting jobId/runId (always) and entity/recordId
// (when the firing came from an on_transition/on_record_event trigger — a plain schedule job has
// neither) into a JSON body.
// The URL, method, headers and body all come from a tenant admin, so every one of them goes
// through ssrfguard.go first.
// Uses its own *http.Client, not a shared one, for one reason the guard can't cover on its own:
// redirects. An allowed public host answering "302 Location: http://169.254.169.254/" would walk
// straight past a check that only ever saw the first URL. CheckRedirect returning
// http.ErrUseLastResponse makes the first hop the only hop — a webhook that legitimately needs
// to follow one now fails visibly with the 3xx status rather than silently becoming an SSRF
// primitive.
package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/secrets"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// webhookAuthorizationKey is the config key whose credential a webhook may present
// (metap-config's keys::CRON_WEBHOOK_AUTHORIZATION). Spelled as a literal rather than imported
// from a config package so this stays free of that dependency — it never reads tenant_configs at
// all, since the reference is derived from (tenantID, key), not looked up from a row.
const webhookAuthorizationKey = "cron.webhookAuthorization"

type webhookConfig struct {
	URL     string            `json:"url"`
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
	// AuthorizationFromSecret: opt-in, a boolean deliberately — not a reference string. A tenant
	// naming the secret to use would be the exact hole secrets.TenantSecretRef exists to remove:
	// the reference is derived from the job's own tenantID, so a job can only ever present its
	// own tenant's credential, whatever it puts in target_config.
	AuthorizationFromSecret bool `json:"authorizationFromSecret,omitempty"`
	// CredentialID: the id of one of the tenant's named credentials (Workspace > Credentials);
	// its value is sent as the Authorization header (a username and password as Basic). An id, not a reference — the reference is
	// derived from (the job's tenant, this id), so it can only ever reach the job's own tenant's.
	CredentialID string `json:"credentialId,omitempty"`
}

var (
	webhookClientOnce sync.Once
	webhookClient     *http.Client
)

// maxWebhookResponseBytes caps how much of a webhook response is read into memory.
const maxWebhookResponseBytes = 1 << 20

func webhookHTTPClient() *http.Client {
	webhookClientOnce.Do(func() {
		webhookClient = &http.Client{
			Timeout: httpx.DefaultClientTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	})
	return webhookClient
}

// Firing is the run a webhook is called for, with the record that triggered it when one did.
type Firing struct {
	TenantID        uuid.UUID
	JobID           uuid.UUID
	RunID           uuid.UUID
	TriggerEntity   *string
	TriggerRecordID *uuid.UUID
}

// RunWebhook runs one "webhook" target firing (or step).
func RunWebhook(
	ctx context.Context,
	policy WebhookPolicy,
	store secrets.Store,
	run Firing,
	targetConfig json.RawMessage,
) (json.RawMessage, error) {
	tenantID, jobID, runID, triggerEntity, triggerRecordID := run.TenantID, run.JobID, run.RunID, run.TriggerEntity, run.TriggerRecordID
	var cfg webhookConfig
	if err := json.Unmarshal(targetConfig, &cfg); err != nil {
		return nil, err
	}
	method := cfg.Method
	if method == "" {
		method = "POST"
	}

	headerNames := make([]string, 0, len(cfg.Headers))
	for k := range cfg.Headers {
		headerNames = append(headerNames, k)
	}
	// Both checks run before any network call: a rejected job fails with a reason the operator
	// can read in cron_job_runs.error, having sent nothing.
	if err := CheckHeaders(headerNames); err != nil {
		return nil, err
	}
	u, err := policy.Check(ctx, cfg.URL)
	if err != nil {
		return nil, err
	}

	// Only now. The credential is read after the target survived the scheme, IP and allowlist
	// screens, so a secret can never be sent to an address the guard would have rejected.
	// Reversing this ordering would turn this feature back into the credential-forgery primitive
	// audit 04 A#1 closed.
	credential, hasCredential, err := webhookCredential(ctx, store, tenantID, cfg)
	if err != nil {
		return nil, err
	}
	bodyBytes, err := webhookBody(cfg.Body, jobID, runID, triggerEntity, triggerRecordID)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("invalid HTTP method %q: %w", cfg.Method, err)
	}
	req.Header.Set(standard.HeaderContentType, standard.MediaTypeJSON)
	for key, value := range cfg.Headers {
		req.Header.Set(key, value)
	}
	// Set last, so a tenant header map can never shadow it — CheckHeaders already refuses a
	// literal authorization, and this ordering means a future loosening there still could not
	// replace the credential with a chosen value.
	if hasCredential {
		req.Header.Set(standard.HeaderAuthorization, credential)
	}
	httpx.AttachTraceContext(ctx, req)

	resp, err := webhookHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// The URL is tenant-supplied: only the first maxWebhookResponseBytes are ever read, since just
	// 2000 characters of it are kept.
	bodyText, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBytes))
	// Everything below reaches cron_job_runs, which the tenant admin reads back. An upstream that
	// echoes the request would otherwise hand the credential straight back through that surface.
	text := redact(string(bodyText), credential, hasCredential)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("webhook returned %d: %s", resp.StatusCode, truncate(text, 500))
	}
	return json.Marshal(map[string]any{"status": resp.StatusCode, "body": truncate(text, 2000)})
}

// redact replaces every occurrence of the credential just sent with a marker — belt and braces
// rather than the primary defense, but cron_job_runs is read by the same tenant admin who can
// set the webhook URL, so "point the job at a server that echoes headers" is a one-step way to
// read a credential back that the write-only config surface deliberately does not offer.
//
// Also covers the empty-secret case explicitly: replacing every empty substring would otherwise
// shred the whole body.
func redact(text, secret string, hasCredential bool) string {
	if hasCredential && secret != "" {
		return strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	return text
}

// truncate truncates on a rune boundary, not a byte offset — the response body is from a server
// the tenant chose, so a webhook answering with UTF-8 text straddling the byte limit must not
// produce an invalid string.
func truncate(s string, maximum int) string {
	if len(s) <= maximum {
		return s
	}
	end := 0
	for i := range s {
		if i > maximum {
			break
		}
		end = i
	}
	return s[:end] + "..."
}

// webhookCredential reads the Authorization value the job asks for, if any.
func webhookCredential(
	ctx context.Context,
	store secrets.Store,
	tenantID uuid.UUID,
	cfg webhookConfig,
) (string, bool, error) {
	switch {
	case cfg.CredentialID != "":
		value, err := storedCredential(ctx, store, tenantID, cfg.CredentialID)
		return value, err == nil, err
	case cfg.AuthorizationFromSecret:
		value, err := tenantAuthorization(ctx, store, tenantID)
		return value, err == nil, err
	}
	return "", false, nil
}

func storedCredential(
	ctx context.Context,
	store secrets.Store,
	tenantID uuid.UUID,
	id string,
) (string, error) {
	credentialID, err := uuid.Parse(id)
	if err != nil {
		return "", fmt.Errorf("invalid credentialId %q", id)
	}
	if store == nil {
		return "", fmt.Errorf(
			"this job uses a stored credential, but no secret backend is configured for cron-scheduler",
		)
	}
	value, err := store.GetSecret(ctx, secrets.TenantCredentialRef(tenantID, credentialID))
	if err != nil {
		return "", fmt.Errorf(
			"could not read credential %s (deleted, or its secret store is unreachable): %w",
			credentialID,
			err,
		)
	}
	return secrets.AuthorizationFromCredential(value), nil
}

func tenantAuthorization(
	ctx context.Context,
	store secrets.Store,
	tenantID uuid.UUID,
) (string, error) {
	if store == nil {
		return "", fmt.Errorf(
			"this job requests its tenant's stored credential, but no secret backend is configured for cron-scheduler",
		)
	}
	secretRef := secrets.TenantSecretRef(tenantID, webhookAuthorizationKey)
	value, err := store.GetSecret(ctx, secretRef)
	if err != nil {
		// The reference is safe to name (it is derivable from the tenant id); the value is not,
		// and never reaches this string.
		return "", fmt.Errorf(
			"could not resolve this tenant's webhook credential (%s): %w",
			secretRef,
			err,
		)
	}
	return value, nil
}

// webhookBody is the configured body with the identity of the firing added when it is an object.
func webhookBody(
	configured json.RawMessage,
	jobID, runID uuid.UUID,
	triggerEntity *string,
	triggerRecordID *uuid.UUID,
) ([]byte, error) {
	var body any = map[string]any{}
	if len(configured) > 0 {
		if err := json.Unmarshal(configured, &body); err != nil {
			return nil, fmt.Errorf("invalid webhook body: %w", err)
		}
	}
	if obj, ok := body.(map[string]any); ok {
		obj["jobId"] = jobID.String()
		obj["runId"] = runID.String()
		// Only present for an on_transition/on_record_event-triggered firing — a plain schedule
		// job has neither.
		if triggerEntity != nil {
			obj["entity"] = *triggerEntity
		}
		if triggerRecordID != nil {
			obj["recordId"] = triggerRecordID.String()
		}
	}
	return json.Marshal(body)
}
