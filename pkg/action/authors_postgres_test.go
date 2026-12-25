//go:build integration

package action

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/query"
)

func TestARecordNamesWhoCreatedAndChangedIt(t *testing.T) {
	pool := testPool(t)
	ctx, tenant := context.Background(), uuid.New()
	author, editor := adminContext(tenant), adminContext(tenant)
	crud := newCrudService(pool, testOrderEntity())
	named := func(r Record, creator, changer string) {
		t.Helper()
		require.NotNil(t, r.CreatedBy)
		require.NotNil(t, r.UpdatedBy)
		require.Equal(
			t,
			[]string{creator, changer},
			[]string{r.CreatedBy.String(), r.UpdatedBy.String()},
		)
	}

	created, err := crud.Create(
		ctx,
		"test.orders",
		Object{"name": raw("First"), "amount": raw(100)},
		author,
		nil,
	)
	require.NoError(t, err)
	named(created, author.UserID, author.UserID)
	changed, err := crud.Update(
		ctx,
		"test.orders",
		created.ID,
		1,
		Object{"name": raw("Second")},
		editor,
		nil,
	)
	require.NoError(t, err)
	named(changed, author.UserID, editor.UserID)
	got, err := crud.Get(ctx, "test.orders", created.ID, author)
	require.NoError(t, err)
	named(got.Record, author.UserID, editor.UserID)
	list, err := crud.List(ctx, "test.orders", query.ListInput{Limit: 10}, author)
	require.NoError(t, err)
	named(list.Data[0], author.UserID, editor.UserID)

	// A job writes without a person.
	_, err = pool.Exec(ctx, "UPDATE "+ordersTable+" SET created_by = NULL, updated_by = NULL")
	require.NoError(t, err)
	got, err = crud.Get(ctx, "test.orders", created.ID, author)
	require.NoError(t, err)
	require.Nil(t, got.Record.CreatedBy)
	require.NotContains(t, string(raw(got.Record)), "createdBy")
}

func TestAggregateOfNothingIsAnEmptyList(t *testing.T) {
	pool := testPool(t)
	status := "status"
	rows, err := newCrudService(
		pool,
		testOrderEntity(),
	).Aggregate(context.Background(), "test.orders",
		query.AggregateSpec{Metrics: []string{"count"}, GroupBy: &status}, adminContext(uuid.New()))
	require.NoError(t, err)
	require.JSONEq(t, "[]", string(raw(rows)))
}
