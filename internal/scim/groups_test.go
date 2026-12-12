package scim

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin/roles"
	"github.com/metap-org/metap/internal/admin/users"
)

func ops(t *testing.T, raw string) []PatchOp {
	t.Helper()
	var o []PatchOp
	require.NoError(t, json.Unmarshal([]byte(raw), &o))
	return o
}

func TestAGroupIsARoleWithItsMembers(t *testing.T) {
	r := &roles.Role{Id: "r1", Name: "analyst", CreatedAt: "c", UpdatedAt: "u"}
	res := GroupResource(r, MembersOf([]*users.User{{Id: "u1", Email: "a@x.test"}}))
	assert.Equal(t, "r1", res["id"])
	assert.Equal(t, "analyst", res["displayName"])
	members := res["members"].([]map[string]any)
	require.Len(t, members, 1)
	assert.Equal(t, "u1", members[0]["value"])
	assert.Equal(t, "a@x.test", members[0]["display"])
	assert.Equal(t, "/scim/v2/Groups/r1", res["meta"].(map[string]any)["location"])
}

func TestGroupFilterIsDisplayNameEquals(t *testing.T) {
	name, ok := GroupNameFilter(`displayName eq "analyst"`)
	assert.True(t, ok)
	assert.Equal(t, "analyst", name)
	_, ok = GroupNameFilter(`userName eq "a"`)
	assert.False(t, ok)
	_, ok = GroupNameFilter(`displayName co "a"`)
	assert.False(t, ok)
}

func TestGroupPatchReadsTheShapesProvidersSend(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		add  []string
		rem  []string
		repl *[]string
	}{
		{
			"add with path",
			`[{"op":"add","path":"members","value":[{"value":"u1"},{"value":"u2"}]}]`,
			[]string{"u1", "u2"},
			nil,
			nil,
		},
		{
			"add without path",
			`[{"op":"Add","value":{"members":[{"value":"u1"}]}}]`,
			[]string{"u1"},
			nil,
			nil,
		},
		{
			"remove by filter path",
			`[{"op":"remove","path":"members[value eq \"u1\"]"}]`,
			nil,
			[]string{"u1"},
			nil,
		},
		{
			"remove with a list",
			`[{"op":"remove","path":"members","value":[{"value":"u2"}]}]`,
			nil,
			[]string{"u2"},
			nil,
		},
		{"remove all", `[{"op":"remove","path":"members"}]`, nil, nil, &[]string{}},
		{
			"replace",
			`[{"op":"replace","path":"members","value":[{"value":"u3"}]}]`,
			nil,
			nil,
			&[]string{"u3"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, prob := ParseGroupPatch(ops(t, c.raw))
			require.Nil(t, prob)
			assert.Equal(t, c.add, p.Add)
			assert.Equal(t, c.rem, p.Remove)
			assert.Equal(t, c.repl, p.Replace)
		})
	}
}

func TestGroupPatchRefusesWhatItCannotDo(t *testing.T) {
	for _, raw := range []string{
		`[]`,
		`[{"op":"move","path":"members"}]`,
		`[{"op":"remove"}]`,
		`[{"op":"add","path":"members[value eq \"u1\"]","value":[]}]`,
		`[{"op":"add","path":"members","value":"nope"}]`,
	} {
		_, prob := ParseGroupPatch(ops(t, raw))
		require.NotNil(t, prob, raw)
		assert.Equal(t, 400, prob.Status, raw)
	}
}

func TestAGroupsNameCannotChange(t *testing.T) {
	p, prob := ParseGroupPatch(ops(t, `[{"op":"replace","path":"displayName","value":"analyst"}]`))
	require.Nil(t, prob)
	assert.True(t, p.SameName("analyst"))
	assert.False(t, p.SameName("other"))
	p, _ = ParseGroupPatch(ops(t, `[{"op":"replace","path":"displayName","value":5}]`))
	assert.False(t, p.SameName("analyst"))
}

func TestWhatAPatchAddsAndRemovesComparedWithTheCurrentMembers(t *testing.T) {
	current := []string{"u1", "u2"}
	p, _ := ParseGroupPatch(
		ops(
			t,
			`[{"op":"add","path":"members","value":[{"value":"u2"},{"value":"u3"}]},{"op":"remove","path":"members[value eq \"u1\"]"}]`,
		),
	)
	add, remove := p.Target(current)
	assert.Equal(t, []string{"u3"}, add, "u2 is already there")
	assert.Equal(t, []string{"u1"}, remove)

	p, _ = ParseGroupPatch(
		ops(t, `[{"op":"replace","path":"members","value":[{"value":"u2"},{"value":"u4"}]}]`),
	)
	add, remove = p.Target(current)
	assert.Equal(t, []string{"u4"}, add)
	assert.Equal(t, []string{"u1"}, remove)

	p, _ = ParseGroupPatch(ops(t, `[{"op":"remove","path":"members"}]`))
	add, remove = p.Target(current)
	assert.Empty(t, add)
	assert.Equal(t, []string{"u1", "u2"}, remove)
}

func TestABodyNamesItsMembersOnce(t *testing.T) {
	var b GroupBody
	require.NoError(
		t,
		json.Unmarshal(
			[]byte(
				`{"displayName":"x","members":[{"value":"u1"},{"value":" "},{"value":"u1"},{"value":"u2"}]}`,
			),
			&b,
		),
	)
	assert.Equal(t, []string{"u1", "u2"}, b.MemberIDs())
}
