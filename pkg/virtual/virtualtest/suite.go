// Package virtualtest is the conformance suite every virtual.Repository passes: whatever the
// store, a record outside the scope does not exist, a filter narrows, a page never repeats.
package virtualtest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/virtual"
)

// Seed stores a record for a tenant, with its value on each scope dimension.
type Seed func(tenant string, dims map[string]string, rec virtual.Record)

// Factory builds an empty repository of the store under test, and how to put a record in it.
type Factory func(t *testing.T) (virtual.Repository, Seed)

func rec(kind string) virtual.Record {
	return virtual.Record{ID: uuid.New(), Data: map[string]any{"kind": kind}}
}

// Run runs the suite against a store.
func Run(t *testing.T, newRepo Factory) {
	ctx := context.Background()
	tenantA, tenantB := uuid.NewString(), uuid.NewString()

	t.Run("a tenant never sees another tenant's records", func(t *testing.T) {
		repo, seed := newRepo(t)
		mine, theirs := rec("a"), rec("a")
		seed(tenantA, nil, mine)
		seed(tenantB, nil, theirs)

		page, err := repo.Find(ctx, virtual.Query{Scope: scope.ForTenant(tenantA), Limit: 50})
		require.NoError(t, err)
		require.Len(t, page.Records, 1)
		assert.Equal(t, mine.ID, page.Records[0].ID)

		_, err = repo.FindOne(ctx, scope.ForTenant(tenantA), theirs.ID)
		assert.ErrorIs(t, err, virtual.ErrNotFound)
	})

	t.Run("a scope limited on a dimension hides the rest", func(t *testing.T) {
		repo, seed := newRepo(t)
		inZ1, inZ2 := rec("a"), rec("a")
		seed(tenantA, map[string]string{"zone": "z1"}, inZ1)
		seed(tenantA, map[string]string{"zone": "z2"}, inZ2)
		s := scope.ForTenant(tenantA).Limit("zone", "z1")

		page, err := repo.Find(ctx, virtual.Query{Scope: s, Limit: 50})
		require.NoError(t, err)
		require.Len(t, page.Records, 1)
		assert.Equal(t, inZ1.ID, page.Records[0].ID)

		_, err = repo.FindOne(ctx, s, inZ2.ID)
		assert.ErrorIs(t, err, virtual.ErrNotFound)
	})

	t.Run("a filter narrows the result", func(t *testing.T) {
		repo, seed := newRepo(t)
		seed(tenantA, nil, rec("x"))
		seed(tenantA, nil, rec("y"))
		page, err := repo.Find(ctx, virtual.Query{Scope: scope.ForTenant(tenantA), Limit: 50, Filters: [][2]string{{"kind", "x"}}})
		require.NoError(t, err)
		assert.Len(t, page.Records, 1)
	})

	t.Run("pages cover every record exactly once", func(t *testing.T) {
		repo, seed := newRepo(t)
		if !repo.Capabilities().Cursor {
			t.Skip("store has no cursor paging")
		}
		want := map[uuid.UUID]bool{}
		for i := 0; i < 5; i++ {
			r := rec("p")
			want[r.ID] = true
			seed(tenantA, nil, r)
		}
		got := map[uuid.UUID]int{}
		var cursor *string
		for pages := 0; pages < 10; pages++ {
			page, err := repo.Find(ctx, virtual.Query{Scope: scope.ForTenant(tenantA), Limit: 2, Cursor: cursor})
			require.NoError(t, err)
			for _, r := range page.Records {
				got[r.ID]++
			}
			if page.NextCursor == nil {
				break
			}
			cursor = page.NextCursor
		}
		require.Len(t, got, len(want))
		for id, n := range got {
			assert.True(t, want[id])
			assert.Equal(t, 1, n, "record returned more than once")
		}
	})

	t.Run("writes are bound to tenant, scope and version", func(t *testing.T) {
		repo, _ := newRepo(t)
		w, ok := repo.(virtual.Writer)
		if !ok {
			t.Skip("store is read-only")
		}
		s := scope.ForTenant(tenantA)
		now := time.Now().UTC()
		in, err := w.Insert(ctx, s, virtual.Record{ID: uuid.New(), Data: map[string]any{"kind": "a"}, Version: 1, CreatedAt: now, UpdatedAt: now})
		require.NoError(t, err)

		got, err := repo.FindOne(ctx, s, in.ID)
		require.NoError(t, err)
		assert.Equal(t, "a", got.Data["kind"])

		_, err = w.Update(ctx, scope.ForTenant(tenantB), in.ID, 1, map[string]any{"kind": "b"})
		assert.ErrorIs(t, err, virtual.ErrNotFound, "another tenant cannot update")
		_, err = w.Delete(ctx, scope.ForTenant(tenantB), in.ID, 1)
		assert.ErrorIs(t, err, virtual.ErrNotFound, "another tenant cannot delete")

		_, err = w.Update(ctx, s, in.ID, 9, map[string]any{"kind": "b"})
		assert.ErrorIs(t, err, virtual.ErrVersionConflict)

		up, err := w.Update(ctx, s, in.ID, 1, map[string]any{"kind": "b"})
		require.NoError(t, err)
		assert.EqualValues(t, 2, up.Version)
		assert.Equal(t, "b", up.Data["kind"])

		_, err = w.Delete(ctx, s, in.ID, 1)
		assert.ErrorIs(t, err, virtual.ErrVersionConflict)
		_, err = w.Delete(ctx, s, in.ID, 2)
		require.NoError(t, err)
		_, err = repo.FindOne(ctx, s, in.ID)
		assert.ErrorIs(t, err, virtual.ErrNotFound)
	})
}
