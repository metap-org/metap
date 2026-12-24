//go:build integration

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

type registryOf func() (*tenancy.TenantRouting, error)

func (r registryOf) Get(context.Context, uuid.UUID) (*tenancy.TenantRouting, error) { return r() }

func TestWhatTheJobsOfATenantDo(t *testing.T) {
	db, away := testkit.NewPostgres(t), errors.New("no answer")
	for name, c := range map[string]struct {
		status  tenancy.TenantStatus
		failure error
		want    error
	}{
		"active":    {status: tenancy.StatusActive},
		"suspended": {status: tenancy.StatusSuspended, want: queue.ErrTenantClosed},
		"expired":   {status: tenancy.StatusExpired, want: queue.ErrTenantClosed},
		"deleted":   {status: tenancy.StatusDeleted, want: queue.ErrTenantGone},
		"moves":     {status: tenancy.StatusMigrating, want: &tenancy.RouterError{}},
		"no list":   {failure: away, want: away},
	} {
		router := tenancy.NewRouterForRegistry(
			db,
			registryOf(func() (*tenancy.TenantRouting, error) {
				return &tenancy.TenantRouting{
					Status:   c.status,
					Strategy: tenancy.SchemaStrategy("public"),
				}, c.failure
			}),
			secrets.EnvStore{},
		)
		err := openAndReachable(router)(t.Context(), uuid.New())
		if name == "moves" {
			require.ErrorAs(t, err, new(*tenancy.RouterError))
			require.NotErrorIs(t, err, queue.ErrTenantClosed)
			continue
		}
		require.ErrorIs(t, err, c.want, name)
	}
}
