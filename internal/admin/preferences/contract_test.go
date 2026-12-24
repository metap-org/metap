package preferences

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// runStoreContract is what every PreferenceRepository must do, run against the in-memory store (unit tests) and
// against PgPreferenceRepository (integration tests), so the two cannot drift apart.
func runStoreContract(t *testing.T, newStore func(t *testing.T) PreferenceRepository) {
	ctx := context.Background()

	t.Run("nothing saved is no choice", func(t *testing.T) {
		s := newStore(t)
		_, chosen, err := s.Locale(ctx, uuid.New(), uuid.New())
		require.NoError(t, err)
		require.False(t, chosen)
	})

	t.Run("a saved locale reads back and can be changed", func(t *testing.T) {
		s := newStore(t)
		tenant, user := uuid.New(), uuid.New()
		require.NoError(t, s.SetLocale(ctx, tenant, user, "vi"))
		got, chosen, err := s.Locale(ctx, tenant, user)
		require.NoError(t, err)
		require.True(t, chosen)
		require.Equal(t, "vi", got)
		require.NoError(t, s.SetLocale(ctx, tenant, user, "en"))
		got, _, _ = s.Locale(ctx, tenant, user)
		require.Equal(t, "en", got)
	})

	t.Run("members do not share a locale", func(t *testing.T) {
		s := newStore(t)
		tenant, a, b := uuid.New(), uuid.New(), uuid.New()
		require.NoError(t, s.SetLocale(ctx, tenant, a, "vi"))
		_, chosen, err := s.Locale(ctx, tenant, b)
		require.NoError(t, err)
		require.False(t, chosen)
	})
}

func TestMemStoreMeetsTheContract(t *testing.T) {
	runStoreContract(t, func(*testing.T) PreferenceRepository { return newMemStore() })
}
