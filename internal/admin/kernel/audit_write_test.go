package kernel

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/audit"
)

// capturedAudit keeps what is recorded; everything else on the Store is not used here.
type capturedAudit struct {
	audit.Store
	entries []audit.Entry
}

func (c *capturedAudit) Record(_ context.Context, _ uuid.UUID, e audit.Entry) error {
	c.entries = append(c.entries, e)
	return nil
}

func TestANamedIDIsStableAndDependsOnItsKind(t *testing.T) {
	require.Equal(
		t,
		NamedID("config", "auth.passwordMinLength"),
		NamedID("config", "auth.passwordMinLength"),
	)
	require.NotEqual(t, NamedID("config", "x"), NamedID("policies", "x"))
	require.NotEqual(t, NamedID("config", "x"), NamedID("config", "y"))
}

func TestANilAuditStoreRecordsNothingAndDoesNotFail(t *testing.T) {
	WriteAudit(
		context.Background(),
		nil,
		AuditedChange{
			Tenant: uuid.New(),
			Actor:  uuid.New(),
			Entity: "metadata.x",
			ID:     uuid.New(),
			Verb:   audit.ActionUpdate,
			Diff:   map[string][2]any{"a": {1, 2}},
		},
		testNow,
	)
}

func TestAnAdminChangeIsRecordedWithItsActorAndBeforeAfter(t *testing.T) {
	store := &capturedAudit{}
	tenant, actor, id := uuid.New(), uuid.New(), uuid.New()
	WriteAudit(context.Background(), store, AuditedChange{
		Tenant: tenant,
		Actor:  actor,
		Entity: "meta_policies",
		ID:     id,
		Verb:   audit.ActionCreate,
		Diff:   map[string][2]any{"entity": {nil, "waf.zones"}},
	}, testNow)

	require.Len(t, store.entries, 1)
	e := store.entries[0]
	require.Equal(t, tenant, e.TenantID)
	require.Equal(t, id, e.RecordID)
	require.Equal(t, "meta_policies", e.Entity)
	require.Equal(t, audit.ActionCreate, e.Action)
	require.NotNil(t, e.ActorUserID)
	require.Equal(t, actor, *e.ActorUserID)
	require.JSONEq(t, `{"before":null,"after":"waf.zones"}`, string(e.Diff["entity"]))
}

var testNow = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
