package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/tenancy"
)

type elsewhereError struct{}

func (elsewhereError) Error() string         { return "in another cell" }
func (elsewhereError) TenantElsewhere() bool { return true }

type otherCell struct{ here bool }

func (o *otherCell) Partial() bool { return true }

func (o *otherCell) Get(context.Context, uuid.UUID) (*tenancy.TenantRouting, error) {
	if !o.here {
		return nil, elsewhereError{}
	}
	return &tenancy.TenantRouting{
		Status:   tenancy.StatusActive,
		Strategy: tenancy.DedicatedDbStrategy("x"),
	}, nil
}

func TestARequestForATenantElsewhereIsMisdirected(t *testing.T) {
	registry := &otherCell{}
	cache := tenancy.NewRegistryCache(registry)
	cache.KeepWhileAway(time.Hour)
	router := tenancy.NewRouter(nil, cache, nil)
	require.True(t, router.Partial())
	require.False(t, tenancy.NewSingleDatabaseRouter(nil, nil).Partial())
	tenant := uuid.New()

	answer := func(ask bool, status int) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		misdirected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ask {
				_, err := router.PoolFor(r.Context(), tenant)
				require.ErrorContains(t, err, "served elsewhere")
				require.Error(t, router.Reachable(r.Context(), tenant), "its jobs wait")
				if status == 0 {
					status = checkFailure(err).status
				}
			}
			w.WriteHeader(status)
		})).ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/", nil))
		return out
	}
	for _, status := range []int{0, http.StatusUnauthorized, http.StatusInternalServerError} {
		got := answer(true, status)
		assert.Equal(t, http.StatusMisdirectedRequest, got.Code)
		assert.Equal(t, tenant.String(), got.Header().Get(HeaderTenantElsewhere))
	}
	assert.Equal(t, http.StatusOK, answer(true, http.StatusOK).Code, "somebody only looked")
	got := answer(false, http.StatusUnauthorized)
	assert.Equal(t, http.StatusUnauthorized, got.Code)
	assert.Empty(t, got.Header().Get(HeaderTenantElsewhere))
}
