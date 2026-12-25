//go:build integration

package authctx

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/permissiontest"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/testkit"
)

func startRelay(t *testing.T, r *Relay) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); r.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("the relay did not end")
		}
	})
}

func has(c *RolesCache, tenant, user uuid.UUID) bool {
	_, ok := c.cache.Get(tenant.String() + "/" + user.String())
	return ok
}

func TestAChangeOfAnotherProcessIsHeard(t *testing.T) {
	url := testkit.NewDatabaseURL(t)
	ctx := context.Background()
	roles := NewRolesCache(time.Hour)
	tenant, alice, bob := uuid.New(), uuid.New(), uuid.New()
	loads := 0
	policies := permission.NewMatrixStore(
		&permissiontest.Store{},
		func(context.Context, uuid.UUID) ([]permission.PolicyRow, error) { loads++; return nil, nil },
		time.Hour,
	)
	startRelay(t, &Relay{URL: url, Roles: roles, Policies: policies})

	other, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer other.Close(ctx)
	require.Eventually(t, func() bool {
		var listening bool
		err := other.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND query LIKE 'LISTEN%')`).Scan(&listening)
		return err == nil && listening
	}, 5*time.Second, 20*time.Millisecond)
	time.Sleep(100 * time.Millisecond) // it drops all once it listens
	tell := func(c rolestore.Change) {
		body, err := json.Marshal(c)
		require.NoError(t, err)
		_, err = other.Exec(ctx, "SELECT pg_notify($1, $2)", relayChannel, string(body))
		require.NoError(t, err)
	}

	cached(t, roles, tenant, alice)
	cached(t, roles, tenant, bob)
	tell(rolestore.Change{Tenant: tenant, User: alice})
	require.Eventually(
		t,
		func() bool { return !has(roles, tenant, alice) },
		2*time.Second,
		10*time.Millisecond,
	)
	require.True(t, has(roles, tenant, bob), "nobody changed the roles of bob")

	read := func() int {
		_, err := policies.FindContextPolicies(ctx, tenant, "a", "read")
		require.NoError(t, err)
		return loads
	}
	require.Equal(t, 1, read())
	require.Equal(t, 1, read())
	tell(rolestore.Change{Tenant: tenant, Policies: true})
	require.Eventually(t, func() bool { return read() == 2 }, 2*time.Second, 10*time.Millisecond)

	// Changes were missed while the connection was away.
	_, err = other.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND query LIKE 'LISTEN%'`)
	require.NoError(t, err)
	require.Eventually(
		t,
		func() bool { return !has(roles, tenant, bob) },
		5*time.Second,
		20*time.Millisecond,
	)
	cached(t, roles, tenant, bob)
	time.Sleep(100 * time.Millisecond)
	tell(rolestore.Change{Tenant: tenant})
	require.Eventually(
		t,
		func() bool { return !has(roles, tenant, bob) },
		2*time.Second,
		10*time.Millisecond,
	)
}

func TestAChangeMadeHereIsToldTwice(t *testing.T) {
	url := testkit.NewDatabaseURL(t)
	ctx := context.Background()
	other, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer other.Close(ctx)
	_, err = other.Exec(ctx, "LISTEN "+relayChannel)
	require.NoError(t, err)
	// A ping every few milliseconds must not get in the way of a change.
	startRelay(
		t,
		&Relay{
			URL:   url,
			Roles: NewRolesCache(time.Hour),
			again: 50 * time.Millisecond,
			ping:  5 * time.Millisecond,
		},
	)

	tenant, alice := uuid.New(), uuid.New()
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, rolestore.RevokeRole(ctx, quietDB{}, tenant, alice, "admin"))
	for range 2 {
		wait, cancel := context.WithTimeout(ctx, 3*time.Second)
		n, err := other.WaitForNotification(wait)
		cancel()
		require.NoError(t, err)
		var c rolestore.Change
		require.NoError(t, json.Unmarshal([]byte(n.Payload), &c))
		require.Equal(t, rolestore.Change{Tenant: tenant, User: alice}, c)
	}
}
