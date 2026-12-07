package virtual_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
	"github.com/metap-org/metap/pkg/virtual"
)

func group(refs ...permission.ScopeRef) permission.AccessGroup {
	return permission.AccessGroup{Group: permission.RoleGroup{Scopes: refs}}
}

func zone(id string) permission.ScopeRef {
	return permission.ScopeRef{
		Type: "zone",
		ID:   id,
	}
}
func account(id string) permission.ScopeRef {
	return permission.ScopeRef{
		Type: "account",
		ID:   id,
	}
}

func TestScopeFromPlanForEveryCombination(t *testing.T) {
	zoneOnly := []permission.ScopeBinding{{Type: "zone", Field: "zoneId"}}
	both := []permission.ScopeBinding{
		{Type: "zone", Field: "zoneId"},
		{Type: "account", Field: "accountId"},
	}

	cases := []struct {
		name     string
		plan     permission.AccessPlan
		bindings []permission.ScopeBinding
		wantErr  bool
		limits   map[string][]string
	}{
		{"tenant-wide grant is unrestricted", permission.AccessPlan{
			Wide:   true,
			Groups: []permission.AccessGroup{group(zone("z1"))},
		}, zoneOnly, false, map[string][]string{}},
		{
			"one group, one scope",
			permission.AccessPlan{Groups: []permission.AccessGroup{group(zone("z1"))}},
			zoneOnly,
			false,
			map[string][]string{"zone": {"z1"}},
		},
		{
			"groups on the same type are unioned",
			permission.AccessPlan{
				Groups: []permission.AccessGroup{group(zone("z1")), group(zone("z2"))},
			},
			zoneOnly,
			false,
			map[string][]string{"zone": {"z1", "z2"}},
		},
		{
			"a type the entity does not declare is never reached",
			permission.AccessPlan{Groups: []permission.AccessGroup{group(account("a1"))}},
			zoneOnly,
			true,
			nil,
		},
		{
			"undeclared types are ignored beside a declared one",
			permission.AccessPlan{
				Groups: []permission.AccessGroup{group(zone("z1")), group(account("a1"))},
			},
			zoneOnly,
			false,
			map[string][]string{"zone": {"z1"}},
		},
		{
			"two declared types fail closed",
			permission.AccessPlan{
				Groups: []permission.AccessGroup{group(zone("z1")), group(account("a1"))},
			},
			both,
			true,
			nil,
		},
		{"no group, no wide grant", permission.AccessPlan{}, zoneOnly, true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := virtual.ScopeFromPlan(c.plan, c.bindings)
			if c.wantErr {
				require.Error(t, err)
				assert.Error(t, s.Valid(), "a refusal returns the zero scope")
				return
			}
			require.NoError(t, err)
			got := s.Limits()
			require.Len(t, got, len(c.limits))
			for dim, ids := range c.limits {
				assert.ElementsMatch(t, ids, got[dim])
			}
		})
	}
}

func TestAccessByEntityFollowsTheEntityReadPermission(t *testing.T) {
	ctx := context.Background()

	b, _, tenant := serve(
		t,
		virtual.Capabilities{},
		virtual.AccessByEntity(),
		fakePerms{allowed: true},
	)
	_, err := b.List(ctx, "ext.events", query.ListInput{Limit: 5}, rc(tenant))
	require.NoError(t, err)

	b, _, tenant = serve(t, virtual.Capabilities{}, virtual.AccessByEntity(), fakePerms{})
	_, err = b.List(ctx, "ext.events", query.ListInput{Limit: 5}, rc(tenant))
	_, c := code(t, err)
	assert.Equal(t, "forbidden", c)
}
