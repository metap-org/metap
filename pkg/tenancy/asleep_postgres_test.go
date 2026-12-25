//go:build integration

package tenancy_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

// sleepy wakes its tenants after a moment.
type sleepy struct {
	*tenancy.MemoryRegistry
	woken atomic.Int64
	fails atomic.Bool
}

func (s *sleepy) Wake(_ context.Context, id uuid.UUID) error {
	s.woken.Add(1)
	time.Sleep(50 * time.Millisecond)
	if s.fails.Load() {
		return errors.New("no storage")
	}
	s.Set(
		id,
		tenancy.TenantRouting{
			Status:   tenancy.StatusActive,
			Strategy: tenancy.SchemaStrategy("public"),
		},
	)
	return nil
}

func TestTheFirstRequestWakesATenantAndTheOthersWaitWithIt(t *testing.T) {
	registry, id := &sleepy{MemoryRegistry: tenancy.NewMemoryRegistry()}, uuid.New()
	registry.Set(id, tenancy.TenantRouting{Status: tenancy.StatusAsleep})
	router := tenancy.NewRouterForRegistry(
		testkit.NewPostgres(t),
		registry,
		secrets.NewMemoryStore(),
	)

	registry.fails.Store(true)
	_, err := router.PoolFor(t.Context(), id)
	var refused *tenancy.RouterError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, tenancy.ErrTenantMigrating, refused.Kind, "a caller may try again")
	registry.fails.Store(false)
	registry.woken.Store(0)

	// Somebody who leaves does not stop it for the others.
	left, leave := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer leave()
	_, err = router.PoolFor(left, id)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var all sync.WaitGroup
	for range 10 {
		all.Go(func() {
			tx, err := router.Begin(context.Background(), id)
			if err == nil {
				err = tx.Rollback(context.Background())
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	require.EqualValues(t, 1, registry.woken.Load())
}

func TestARegistryThatWakesNobody(t *testing.T) {
	registry, id := tenancy.NewMemoryRegistry(), uuid.New()
	registry.Set(id, tenancy.TenantRouting{Status: tenancy.StatusAsleep})
	router := tenancy.NewRouterForRegistry(nil, registry, secrets.NewMemoryStore())
	_, err := router.PoolFor(t.Context(), id)
	var refused *tenancy.RouterError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, tenancy.ErrTenantMigrating, refused.Kind)
}
