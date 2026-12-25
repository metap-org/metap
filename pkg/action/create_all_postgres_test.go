//go:build integration

package action

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

func createAllService(t *testing.T) (*Service, *permission.RequestContext, func(uuid.UUID) int) {
	t.Helper()
	pool := testPool(t)
	tenant := uuid.New()
	t.Cleanup(func() { cleanupTenant(t, pool, tenant) })
	unique := testOrderEntity()
	unique.Name, unique.TableName = "test.unique_widgets", "entities.test_unique_widgets"
	unique.Workflow = nil
	unique.Fields = []metadata.EntityField{
		{
			Name:     "sku",
			Label:    "SKU",
			Kind:     metadata.KindString,
			Required: boolPtr(true),
			Unique:   boolPtr(true),
		},
	}
	_, err := pool.Exec(
		context.Background(),
		`DROP TABLE IF EXISTS entities.test_unique_widgets CASCADE`,
	)
	require.NoError(t, err)
	reg := metadata.NewMetadataRegistry()
	for _, e := range []metadata.EntityDefinition{auditedOrderEntity(), parentEntity(), childEntity(), unique} {
		reconcileEntities(pool, e)
		require.NoError(t, reg.Register(e))
	}
	var ptr atomic.Pointer[metadata.MetadataRegistry]
	ptr.Store(reg)
	service := WithAudit(
		testRouter(pool),
		&ptr,
		testPermissions(pool),
		audit.NewPostgresStore(pool),
	)
	return service, adminContext(tenant), func(id uuid.UUID) int { return countOutbox(t, pool, id) }
}

func TestCreateAllWritesWhatCreateWrites(t *testing.T) {
	service, rc, outboxRows := createAllService(t)
	ctx := context.Background()
	reason := "an import"
	one, err := service.Create(ctx, "test.audited_orders", Object{"name": raw("a")}, rc, &reason)
	require.NoError(t, err)

	order, parent, child := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, service.CreateAll(ctx, []New{
		{Entity: "test.audited_orders", ID: order, Data: Object{"name": raw("a")}},
		{Entity: "test.parents", ID: parent, Data: Object{"name": raw("above")}},
		{Entity: "test.children", ID: child, Data: Object{"parentId": raw(parent)}},
	}, rc, &reason))

	got, err := service.Get(ctx, "test.audited_orders", order, rc)
	require.NoError(t, err)
	assert.Equal(t, one.Data, got.Record.Data)
	assert.Equal(t, one.Status, got.Record.Status, "the workflow starts as with Create")
	assert.Equal(t, one.Version, got.Record.Version)
	assert.Equal(t, one.CreatedBy, got.Record.CreatedBy)
	assert.Equal(t, outboxRows(one.ID), outboxRows(order), "events and history")
	below, err := service.Get(ctx, "test.children", child, rc)
	require.NoError(t, err)
	assert.JSONEq(t, string(raw(parent)), string(below.Record.Data["parentId"]))
}

func TestCreateAllKeepsAllOrNothing(t *testing.T) {
	service, rc, outboxRows := createAllService(t)
	ctx := context.Background()
	widget := func(sku string) New {
		return New{Entity: "test.unique_widgets", ID: uuid.New(), Data: Object{"sku": raw(sku)}}
	}
	order := New{Entity: "test.audited_orders", ID: uuid.New(), Data: Object{"name": raw("a")}}

	err := service.CreateAll(ctx, []New{order, widget("A"), widget("A")}, rc, nil)
	refused := requireServiceError(t, err, 409, "unique_violation")
	assert.Contains(t, refused.FieldErrors, "sku")
	assert.Zero(t, outboxRows(order.ID))

	err = service.CreateAll(
		ctx,
		[]New{order, {Entity: "test.unique_widgets", ID: uuid.New(), Data: Object{}}},
		rc,
		nil,
	)
	refused = requireServiceError(t, err, 400, refusedCode(err))
	assert.Contains(t, refused.FieldErrors, "sku")

	assert.ErrorContains(
		t,
		service.CreateAll(ctx, []New{{Entity: "test.parents", Data: Object{}}}, rc, nil),
		"no id",
	)

	nobody := *rc
	nobody.Roles = []string{"guest"}
	assert.Error(
		t,
		service.CreateAll(ctx, []New{order}, &nobody, nil),
		"it asks for the same rights as Create",
	)

	list, err := service.List(ctx, "test.unique_widgets", query.ListInput{Limit: 10}, rc)
	require.NoError(t, err)
	assert.Empty(t, list.Data)
	_, err = service.Get(ctx, "test.audited_orders", order.ID, rc)
	assert.Error(t, err)
}

func refusedCode(err error) string {
	if e, ok := AsError(err); ok {
		return e.Code
	}
	return ""
}
