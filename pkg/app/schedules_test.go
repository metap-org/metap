package app

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

type listing struct{ all []tenancy.TenantSummary }

func (l listing) Get(context.Context, uuid.UUID) (*tenancy.TenantRouting, error) { return nil, nil }

func (l listing) List(context.Context) ([]tenancy.TenantSummary, error) { return l.all, nil }

func TestWhoGetsTheJobsOfASchedule(t *testing.T) {
	ctx, open, moving := context.Background(), uuid.New(), uuid.New()
	tenants, err := scheduledTenants(listing{[]tenancy.TenantSummary{
		{ID: open, Status: tenancy.StatusActive},
		{ID: moving, Status: tenancy.StatusMigrating},
		{ID: uuid.New(), Status: tenancy.StatusSuspended},
		{ID: uuid.New(), Status: tenancy.StatusDeleted},
	}}, uuid.Nil)
	require.NoError(t, err)
	got, err := tenants(ctx)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{open, moving}, got)

	single := uuid.New()
	tenants, err = scheduledTenants(nil, single)
	require.NoError(t, err)
	got, err = tenants(ctx)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{single}, got)

	_, err = scheduledTenants(registryWithoutList{}, single)
	require.Error(t, err)
}

type registryWithoutList struct{}

func (registryWithoutList) Get(context.Context, uuid.UUID) (*tenancy.TenantRouting, error) {
	return nil, nil
}

func TestAScheduleNeedsAJobOfTheService(t *testing.T) {
	jobs := func(*web.State) (map[string]queue.Handler, error) { return map[string]queue.Handler{"a": {}}, nil }
	for name, opts := range map[string]Options{
		"a kind without a handler": {Jobs: jobs, Schedules: []queue.Schedule{{Kind: "b", Cron: "0 2 * * *"}}},
		"no jobs":                  {Schedules: []queue.Schedule{{Kind: "a", Cron: "0 2 * * *"}}},
		"a bad expression":         {Jobs: jobs, Schedules: []queue.Schedule{{Kind: "a", Cron: "daily"}}},
	} {
		_, err := startJobs(context.Background(), &web.State{}, opts, nil, nil)
		require.Error(t, err, name)
	}
}
