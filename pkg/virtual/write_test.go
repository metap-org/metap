package virtual_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/crud"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/virtual"
)

type journalSpy struct {
	mu      sync.Mutex
	written []virtual.Written
	fail    bool
}

func (j *journalSpy) Record(_ context.Context, w virtual.Written) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.written = append(j.written, w)
	if j.fail {
		return errors.New("outbox down")
	}
	return nil
}

func writableDef() metadata.EntityDefinition {
	d := def()
	d.Fields = append(d.Fields, metadata.NewField("zoneId", "Zone", metadata.KindString))
	d.Scopes = []permission.ScopeBinding{metadata.Scope("zone", "zoneId")}
	return d
}

func writable(t *testing.T) (*virtual.Backend, *virtual.Memory, *journalSpy, string) {
	t.Helper()
	repo := &virtual.Memory{DimFields: map[string]string{"zone": "zoneId"}}
	e, err := virtual.Declare(writableDef(), repo, virtual.AccessByRoles("analyst"))
	require.NoError(t, err)
	spy := &journalSpy{}
	b, err := virtual.New(fakePerms{}, e)
	require.NoError(t, err)
	return b.WithJournal(spy), repo, spy, uuid.NewString()
}

func obj(t *testing.T, kv map[string]any) crud.JsonObject {
	t.Helper()
	out := crud.JsonObject{}
	for k, v := range kv {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		out[k] = raw
	}
	return out
}

func TestCreateValidatesWritesAndJournals(t *testing.T) {
	b, _, spy, tenant := writable(t)
	ctx, caller := context.Background(), rc(tenant, "analyst")

	_, err := b.Create(ctx, "ext.events", obj(t, map[string]any{"kind": 12}), caller, nil)
	status, c := code(t, err)
	assert.Equal(t, uint16(http.StatusBadRequest), status)
	assert.Equal(t, errcode.ValidationFailed, c)
	assert.Empty(t, spy.written, "a refused write leaves no journal entry")

	dto, err := b.Create(ctx, "ext.events", obj(t, map[string]any{"kind": "login", "zoneId": "z1"}), caller, nil)
	require.NoError(t, err)
	assert.EqualValues(t, 1, dto.Version)
	require.Len(t, spy.written, 1)
	assert.Equal(t, "ext.events", spy.written[0].Entity)
	assert.Nil(t, spy.written[0].Before)

	got, err := b.Get(ctx, "ext.events", dto.ID, caller)
	require.NoError(t, err)
	assert.JSONEq(t, `"login"`, string(got.Record.Data["kind"]))
}

func TestAJournalFailureDoesNotUndoTheWrite(t *testing.T) {
	b, _, spy, tenant := writable(t)
	spy.fail = true
	ctx, caller := context.Background(), rc(tenant, "analyst")

	dto, err := b.Create(ctx, "ext.events", obj(t, map[string]any{"kind": "x"}), caller, nil)
	require.NoError(t, err)
	_, err = b.Get(ctx, "ext.events", dto.ID, caller)
	require.NoError(t, err, "the store changed and the caller is told so")
}

func TestUpdateAndDeleteAreBoundToTheCallersTenant(t *testing.T) {
	b, _, spy, tenant := writable(t)
	ctx, mine := context.Background(), rc(tenant, "analyst")
	other := rc(uuid.NewString(), "analyst")

	dto, err := b.Create(ctx, "ext.events", obj(t, map[string]any{"kind": "a"}), mine, nil)
	require.NoError(t, err)

	_, err = b.Update(ctx, "ext.events", dto.ID, 1, obj(t, map[string]any{"kind": "b"}), other, nil)
	_, c := code(t, err)
	assert.Equal(t, errcode.RecordNotFound, c)
	_, err = b.Delete(ctx, "ext.events", dto.ID, 1, other, nil)
	_, c = code(t, err)
	assert.Equal(t, errcode.RecordNotFound, c)

	_, err = b.Update(ctx, "ext.events", dto.ID, 7, obj(t, map[string]any{"kind": "b"}), mine, nil)
	status, c := code(t, err)
	assert.Equal(t, uint16(http.StatusConflict), status)
	assert.Equal(t, errcode.VersionConflict, c)

	up, err := b.Update(ctx, "ext.events", dto.ID, 1, obj(t, map[string]any{"kind": "b"}), mine, nil)
	require.NoError(t, err)
	assert.EqualValues(t, 2, up.Version)
	require.Len(t, spy.written, 2)
	assert.Equal(t, "a", spy.written[1].Before["kind"])
	assert.Equal(t, "b", spy.written[1].After["kind"])

	_, err = b.Delete(ctx, "ext.events", dto.ID, 2, mine, nil)
	require.NoError(t, err)
	_, err = b.Get(ctx, "ext.events", dto.ID, mine)
	_, c = code(t, err)
	assert.Equal(t, errcode.RecordNotFound, c)
}
