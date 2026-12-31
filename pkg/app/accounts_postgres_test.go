//go:build integration

package app

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
	"github.com/metap-org/metap/pkg/web"
)

type directory struct {
	tenancy.NoLifecycle
	tenant uuid.UUID
	at     time.Time
	people map[string]string
}

func (d *directory) ReportMembers(
	_ context.Context,
	tenant uuid.UUID,
	at time.Time,
	people map[string]string,
) error {
	d.tenant, d.at, d.people = tenant, at, people
	return nil
}

func TestAChangeOfTheMembersIsReported(t *testing.T) {
	ctx, db, tenant := t.Context(), testkit.NewPostgres(t), uuid.New()
	t.Cleanup(func() { identity.OnMembersChanged(nil) })
	known := &directory{}
	state := &web.State{
		Pool:   db,
		Router: tenancy.NewSingleDatabaseRouter(db, secrets.NewMemoryStore()),
	}
	opts := Options{
		Lifecycle: known,
		Jobs:      func(*web.State) (map[string]queue.Handler, error) { return map[string]queue.Handler{"own": {}}, nil },
	}
	require.Empty(
		t,
		reportMembers(state, opts).Schedules,
		"without an accounts service nobody asks for the members",
	)

	state.Providers = []*sso.Provider{{Key: sso.AccountsKey, Accounts: true}}
	reporting := reportMembers(state, opts)
	require.Len(t, reporting.Schedules, 1)
	handlers, err := reporting.Jobs(state)
	require.NoError(t, err)
	require.Contains(t, handlers, "own")

	jobs := func() (n int) {
		require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events
			WHERE aggregate_type = $1`, membersJob).Scan(&n))
		return n
	}
	mai, _, err := identity.AddMember(
		ctx,
		db,
		identity.NewMember{TenantID: tenant, Email: "Mai@Shop.vn"},
	)
	require.NoError(t, err)
	lan, _, err := identity.AddMember(ctx, db,
		identity.NewMember{TenantID: tenant, Email: "lan@shop.vn", Status: identity.StatusInvited})
	require.NoError(t, err)
	_, _, err = identity.AddMember(ctx, db, identity.NewMember{
		TenantID: tenant, Email: "robot@shop.vn", AuthProvider: identity.ServiceAccountProvider,
	})
	require.NoError(t, err)
	assert.Equal(t, 3, jobs())

	require.NoError(t, handlers[membersJob].Run(ctx, queue.Job{Tenant: tenant}))
	assert.Equal(t, tenant, known.tenant)
	assert.WithinDuration(t, time.Now(), known.at, time.Minute)
	assert.Equal(
		t,
		map[string]string{"mai@shop.vn": "active", "lan@shop.vn": "invited"},
		known.people,
	)

	require.NoError(t, identity.RemoveMember(ctx, db, tenant, lan.ID, time.Now()))
	require.NoError(
		t,
		identity.SetMemberStatus(ctx, db, tenant, mai.ID, identity.StatusDisabled, time.Now()),
	)
	assert.Equal(t, 5, jobs())
	require.NoError(t, handlers[membersJob].Run(ctx, queue.Job{Tenant: tenant}))
	assert.Empty(t, known.people)
}
