package virtual

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

// tenantOnly satisfies ScopeResolver for tests whose Access ignores the permission service.
type tenantOnly struct{ ScopeResolver }

func (tenantOnly) ScopedTenant(rc *permission.RequestContext) (uuid.UUID, error) {
	return uuid.Parse(rc.TenantID)
}

func zoneLimited(zone string) Access {
	return accessFunc{
		write: true,
		fn: func(_ context.Context, p ScopeResolver, _ *metadata.EntityDefinition, rc *permission.RequestContext, _ permission.EntityAction) (scope.Scope, error) {
			_, err := p.ScopedTenant(rc)
			return scope.All().Limit("zone", zone), err
		},
	}
}

func obj(t *testing.T, kv map[string]any) action.Object {
	t.Helper()
	out := action.Object{}
	for k, v := range kv {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		out[k] = raw
	}
	return out
}

func status(t *testing.T, err error) (uint16, string) {
	t.Helper()
	var se *action.Error
	require.ErrorAs(t, err, &se)
	return se.Status, se.Code
}

func TestAScopedCallerCannotCreateOrMoveRecordsOutOfScope(t *testing.T) {
	repo := &Memory{DimFields: map[string]string{"zone": "zoneId"}}
	def := metadata.EntityDefinition{
		Name:  "ext.events",
		Label: "Events",
		Fields: []metadata.EntityField{
			metadata.NewField("kind", "Kind", metadata.KindString),
			metadata.NewField("zoneId", "Zone", metadata.KindString),
		},
		ListViews: []metadata.EntityListView{
			{Name: "all", Label: "All", Fields: []string{"kind"}, MaxLimit: 10},
		},
		Scopes: []permission.ScopeBinding{metadata.Scope("zone", "zoneId")},
	}
	e, err := Declare(def, repo, zoneLimited("z1"))
	require.NoError(t, err)
	b, err := New(tenantOnly{}, e)
	require.NoError(t, err)
	tenant := uuid.NewString()
	ctx, caller := context.Background(), &permission.RequestContext{
		TenantID: tenant,
		UserID:   "u",
	}

	_, err = b.Create(
		ctx,
		"ext.events",
		obj(t, map[string]any{"kind": "a", "zoneId": "z2"}),
		caller,
		nil,
	)
	st, _ := status(t, err)
	assert.Equal(t, uint16(http.StatusForbidden), st, "outside the caller's zone")

	_, err = b.Create(ctx, "ext.events", obj(t, map[string]any{"kind": "a"}), caller, nil)
	st, _ = status(t, err)
	assert.Equal(t, uint16(http.StatusForbidden), st, "a limited caller must say which zone")

	dto, err := b.Create(
		ctx,
		"ext.events",
		obj(t, map[string]any{"kind": "a", "zoneId": "z1"}),
		caller,
		nil,
	)
	require.NoError(t, err)

	_, err = b.Update(
		ctx,
		"ext.events",
		dto.ID,
		1,
		obj(t, map[string]any{"zoneId": "z2"}),
		caller,
		nil,
	)
	st, _ = status(t, err)
	assert.Equal(t, uint16(http.StatusForbidden), st, "moving a record out of scope")

	foreign := Record{
		ID:      uuid.New(),
		Version: 1,
		Data:    map[string]any{"kind": "x", "zoneId": "z2"},
	}
	repo.Add(map[string]string{"zone": "z2"}, foreign)
	_, err = b.Delete(ctx, "ext.events", foreign.ID, 1, caller, nil)
	_, c := status(t, err)
	assert.Equal(
		t,
		errcode.RecordNotFound,
		c,
		"another zone's record does not exist for this caller",
	)
}
