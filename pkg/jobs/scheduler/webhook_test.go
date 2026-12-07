package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/metap-org/metap/pkg/secrets"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Live verification (a real outbound HTTP call, against a real test server) that an
// on_record_event/on_transition-triggered firing's entity/recordId actually reach the webhook
// body.
func TestInjectsEntityAndRecordIDWhenTheFiringHasTriggerContext(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	policy := WebhookPolicy{AllowPrivateTargets: true}
	jobID := uuid.New()
	runID := uuid.New()
	recordID := uuid.New()
	entity := "crm.customers"
	targetConfig, _ := json.Marshal(map[string]any{"url": srv.URL})

	_, err := RunWebhook(
		context.Background(),
		policy,
		nil,
		Firing{
			TenantID:        uuid.New(),
			JobID:           jobID,
			RunID:           runID,
			TriggerEntity:   &entity,
			TriggerRecordID: &recordID,
		},
		targetConfig,
	)
	require.NoError(t, err, "webhook call failed")

	if gotBody["jobId"] != jobID.String() {
		assert.Fail(t, fmt.Sprintf("jobId = %v, want %v", gotBody["jobId"], jobID.String()))
	}
	if gotBody["runId"] != runID.String() {
		assert.Fail(t, fmt.Sprintf("runId = %v, want %v", gotBody["runId"], runID.String()))
	}
	assert.Equal(t, entity, gotBody["entity"], "entity = %v, want %v", gotBody["entity"], entity)
	if gotBody["recordId"] != recordID.String() {
		assert.Fail(
			t,
			fmt.Sprintf("recordId = %v, want %v", gotBody["recordId"], recordID.String()),
		)
	}
}

// A plain schedule-triggered job has no trigger context — entity/recordId must not appear at
// all (not even null), so a receiver can distinguish "no context" from "context happened to be
// empty".
func TestOmitsEntityAndRecordIDWhenTheFiringHasNoTriggerContext(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	policy := WebhookPolicy{AllowPrivateTargets: true}
	targetConfig, _ := json.Marshal(map[string]any{"url": srv.URL})

	_, err := RunWebhook(
		context.Background(),
		policy,
		nil,
		Firing{
			TenantID: uuid.New(),
			JobID:    uuid.New(),
			RunID:    uuid.New(),
		},
		targetConfig,
	)
	require.NoError(t, err, "webhook call failed")

	_, ok := gotBody["entity"]
	assert.False(t, ok, "entity must not be present")
	_, ok = gotBody["recordId"]
	assert.False(t, ok, "recordId must not be present")
}

// The response body is what a tenant admin reads back from meta_cron_job_runs, so a credential
// echoed by the upstream must not survive the trip.
func TestRedactRemovesAnEchoedCredentialFromAResponseBody(t *testing.T) {
	body := `{"received":{"authorization":"Bearer sk_live_abc123"}}`
	out := redact(body, "Bearer sk_live_abc123", true)
	assert.NotContains(t, out, "sk_live_abc123", "credential leaked: %s", out)
	assert.Contains(t, out, "[REDACTED]", "expected redaction marker: %s", out)
}

func TestRedactLeavesABodyAloneWhenNoCredentialWasSent(t *testing.T) {
	body := `{"ok":true}`
	got := redact(body, "", false)
	assert.Equal(t, body, got, "got %q, want %q", got, body)
	// An empty secret must not turn into "replace every empty substring", which would insert a
	// marker between every character of the body.
	got = redact(body, "", true)
	assert.Equal(t, body, got, "got %q, want %q", got, body)
}

// A tenant opts in with a boolean; there is no field for naming which secret, because the
// reference is derived from the job's own tenant.
func TestTheConfigCarriesAnOptInFlagAndNoSecretReference(t *testing.T) {
	var cfg webhookConfig
	raw := []byte(
		`{"url":"https://api.example.com/hook","authorizationFromSecret":true,"secretRef":"METAP_TENANT_SOMEONEELSE_CRON_WEBHOOKAUTHORIZATION"}`,
	)
	require.NoError(t, json.Unmarshal(raw, &cfg))
	assert.True(t, cfg.AuthorizationFromSecret, "expected AuthorizationFromSecret to be true")

	var def webhookConfig
	require.NoError(t, json.Unmarshal([]byte(`{"url":"https://api.example.com/hook"}`), &def))
	assert.False(
		t,
		def.AuthorizationFromSecret,
		"a job must not send a credential unless it asked to",
	)
}

func TestTruncateKeepsShortStringsWhole(t *testing.T) {
	got := truncate("abc", 10)
	assert.Equal(t, "abc", got, "got %q", got)
}

func TestTruncateDoesNotPanicOnAMultibyteBoundary(t *testing.T) {
	// "é" is 2 bytes: cutting at byte 5 lands mid-character.
	s := "abcdéfgh"
	out := truncate(s, 5)
	assert.True(t, strings.HasSuffix(out, "..."), "expected ... suffix, got %q", out)
}

func TestTruncateHandlesAStringThatIsEntirelyMultibyte(t *testing.T) {
	s := "🙂🙂🙂🙂"
	out := truncate(s, 5)
	assert.True(t, strings.HasSuffix(out, "..."), "expected ... suffix, got %q", out)
}

// mapSecrets is a secrets.Store over a map of reference -> value.
type mapSecrets map[string]string

func (m mapSecrets) DbCredentials(context.Context, string) (*secrets.DbCreds, error) {
	return nil, fmt.Errorf("not used")
}
func (m mapSecrets) GetSecret(_ context.Context, ref string) (string, error) {
	if v, ok := m[ref]; ok {
		return v, nil
	}
	return "", fmt.Errorf("no secret %s", ref)
}
func (m mapSecrets) PutSecret(context.Context, string, string) error { return nil }
func (m mapSecrets) DeleteSecret(context.Context, string) error      { return nil }

// A webhook that names one of the tenant's credentials sends its value as the Authorization
// header — and the reference is derived from the JOB's tenant, so naming another tenant's
// credential id reaches nothing.
func TestWebhookSendsTheNamedCredentialOfItsOwnTenantOnly(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tenant, other, credential := uuid.New(), uuid.New(), uuid.New()
	secrets := mapSecrets{secrets.TenantCredentialRef(tenant, credential): "Bearer mine"}
	policy := WebhookPolicy{AllowPrivateTargets: true}
	config, _ := json.Marshal(map[string]any{"url": srv.URL, "credentialId": credential.String()})

	_, err := RunWebhook(
		context.Background(),
		policy,
		secrets,
		Firing{
			TenantID: tenant,
			JobID:    uuid.New(),
			RunID:    uuid.New(),
		},
		config,
	)
	require.NoError(t, err)
	assert.Equal(t, "Bearer mine", gotAuth)

	gotAuth = ""
	_, err = RunWebhook(
		context.Background(),
		policy,
		secrets,
		Firing{
			TenantID: other,
			JobID:    uuid.New(),
			RunID:    uuid.New(),
		},
		config,
	)
	require.Error(t, err, "the same credential id under another tenant resolves to nothing")
	assert.Empty(t, gotAuth, "nothing was sent")

	bad, _ := json.Marshal(map[string]any{"url": srv.URL, "credentialId": "not-a-uuid"})
	_, err = RunWebhook(
		context.Background(),
		policy,
		secrets,
		Firing{
			TenantID: tenant,
			JobID:    uuid.New(),
			RunID:    uuid.New(),
		},
		bad,
	)
	require.Error(t, err)
}

// A username-and-password credential goes out as HTTP Basic.
func TestWebhookSendsAUserPassCredentialAsBasic(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tenant, credential := uuid.New(), uuid.New()
	secrets := mapSecrets{
		secrets.TenantCredentialRef(tenant, credential): secrets.EncodeUserPass("alice", "s3:cret"),
	}
	config, _ := json.Marshal(map[string]any{"url": srv.URL, "credentialId": credential.String()})

	_, err := RunWebhook(
		context.Background(),
		WebhookPolicy{AllowPrivateTargets: true},
		secrets,
		Firing{
			TenantID: tenant,
			JobID:    uuid.New(),
			RunID:    uuid.New(),
		},
		config,
	)
	require.NoError(t, err)
	user, pass, ok := (&http.Request{Header: http.Header{"Authorization": {gotAuth}}}).BasicAuth()
	require.True(t, ok, "got %q", gotAuth)
	assert.Equal(t, []string{"alice", "s3:cret"}, []string{user, pass})
}
