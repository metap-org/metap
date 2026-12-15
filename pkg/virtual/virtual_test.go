package virtual_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
	"github.com/metap-org/metap/pkg/virtual"
	"github.com/metap-org/metap/pkg/virtual/virtualtest"
)

func TestMemoryPassesTheConformanceSuite(t *testing.T) {
	virtualtest.Run(t, func(*testing.T) (virtual.Repository, virtualtest.Seed) {
		m := &virtual.Memory{Caps: virtual.Capabilities{
			Cursor: true,
			Offset: true,
			Total:  true,
			Search: true,
		}}
		return m, m.Add
	})
}

// fakePerms stands in for PermissionService.
type fakePerms struct {
	scope   scope.Scope
	allowed bool
}

var _ virtual.ScopeResolver = (*fakePerms)(nil)

func (f fakePerms) ScopeFor(
	context.Context,
	*permission.RequestContext,
	string,
	string,
) (scope.Scope, permission.PermissionDecision, error) {
	if !f.allowed {
		return scope.Scope{}, permission.Forbidden(), nil
	}
	return f.scope, permission.Allowed(), nil
}

func (f fakePerms) CanReadEntity(
	context.Context,
	*permission.RequestContext,
	string,
) (permission.PermissionDecision, error) {
	if f.allowed {
		return permission.Allowed(), nil
	}
	return permission.Forbidden(), nil
}

func (f fakePerms) CanCreateEntity(
	c context.Context,
	r *permission.RequestContext,
	e string,
) (permission.PermissionDecision, error) {
	return f.CanReadEntity(c, r, e)
}

func (f fakePerms) CanUpdateEntity(
	c context.Context,
	r *permission.RequestContext,
	e string,
) (permission.PermissionDecision, error) {
	return f.CanReadEntity(c, r, e)
}

func (f fakePerms) CanDeleteEntity(
	c context.Context,
	r *permission.RequestContext,
	e string,
) (permission.PermissionDecision, error) {
	return f.CanReadEntity(c, r, e)
}

func (fakePerms) LoadSnapshot(
	context.Context,
	uuid.UUID,
	string,
) (*permission.PermissionSnapshot, error) {
	return nil, nil
}

func (fakePerms) ScopedTenant(rc *permission.RequestContext) (uuid.UUID, error) {
	return uuid.Parse(rc.TenantID)
}

func def() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:  "ext.events",
		Label: "Events",
		Fields: []metadata.EntityField{
			metadata.NewField("kind", "Kind", metadata.KindString).Sort(),
		},
		ListViews: []metadata.EntityListView{{Name: "all", Label: "All", Fields: []string{"kind"},
			Filters: []string{"kind"}, MaxLimit: 3, DefaultSort: metadata.Ptr("kind")}},
	}
}

func serve(
	t *testing.T,
	caps virtual.Capabilities,
	access virtual.Access,
	perms fakePerms,
) (*virtual.Backend, *virtual.Memory, string) {
	t.Helper()
	repo := &virtual.Memory{Caps: caps}
	e, err := virtual.Declare(def(), readOnlyRepo{repo}, access)
	require.NoError(t, err)
	b, err := virtual.New(perms, e)
	require.NoError(t, err)
	return b, repo, uuid.NewString()
}

func rc(tenant string, roles ...string) *permission.RequestContext {
	return &permission.RequestContext{
		TenantID: tenant,
		UserID:   "u",
		Roles:    roles,
	}
}

func code(t *testing.T, err error) (uint16, string) {
	t.Helper()
	var se *action.Error
	require.ErrorAs(t, err, &se)
	return se.Status, se.Code
}

func TestDeclareFillsANominalTableName(t *testing.T) {
	e, err := virtual.Declare(def(), &virtual.Memory{}, virtual.AccessByRoles("x"))
	require.NoError(t, err)
	assert.Equal(t, "external.ext_events", e.Def.TableName)
}

func TestDeclareRefusesWhatAStoreCannotHonour(t *testing.T) {
	repo := &virtual.Memory{}
	access := virtual.AccessByRoles("x")

	_, err := virtual.Declare(def(), repo, nil)
	assert.Error(t, err, "no access option")

	d := def()
	d.Workflow = &metadata.EntityWorkflow{}
	_, err = virtual.Declare(d, repo, access)
	assert.Error(t, err, "workflow")

	d = def()
	d.Audit = &metadata.EntityAuditConfig{Enabled: true}
	_, err = virtual.Declare(d, repo, access)
	assert.Error(t, err, "audit")

	d = def()
	d.Fields = append(d.Fields, metadata.RefField("zoneId", "Zone", "waf.zones", "name"))
	_, err = virtual.Declare(d, repo, access)
	assert.Error(t, err, "reference with foreign key")

	d = def()
	d.Name = "Bad Name"
	_, err = virtual.Declare(d, repo, access)
	assert.Error(t, err, "name that gives no table name")
}

func TestAccessByRolesLetsInOnlyThoseRoles(t *testing.T) {
	b, _, tenant := serve(t, virtual.Capabilities{}, virtual.AccessByRoles("analyst"), fakePerms{})

	_, err := b.List(
		context.Background(),
		"ext.events",
		query.ListInput{Limit: 10},
		rc(tenant, "analyst"),
	)
	require.NoError(t, err)

	_, err = b.List(
		context.Background(),
		"ext.events",
		query.ListInput{Limit: 10},
		rc(tenant, "viewer"),
	)
	status, c := code(t, err)
	assert.Equal(t, uint16(http.StatusForbidden), status)
	assert.Equal(t, errcode.Forbidden, c)
}

func TestAccessByResourceReadsThroughTheScopeItIsGiven(t *testing.T) {
	tenant := uuid.NewString()
	perms := fakePerms{
		allowed: true,
		scope:   scope.All().Limit("zone", "z1"),
	}
	b, repo, _ := serve(
		t,
		virtual.Capabilities{},
		virtual.AccessByResource("waf.security_events", "read"),
		perms,
	)
	mine, other := virtual.Record{
		ID:   uuid.New(),
		Data: map[string]any{"kind": "a"},
	}, virtual.Record{
		ID:   uuid.New(),
		Data: map[string]any{"kind": "b"},
	}
	repo.Add(map[string]string{"zone": "z1"}, mine)
	repo.Add(map[string]string{"zone": "z2"}, other)

	res, err := b.List(context.Background(), "ext.events", query.ListInput{Limit: 10}, rc(tenant))
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	assert.Equal(t, mine.ID, res.Data[0].ID)

	_, err = b.Get(context.Background(), "ext.events", other.ID, rc(tenant))
	status, c := code(t, err)
	assert.Equal(t, uint16(http.StatusNotFound), status)
	assert.Equal(t, errcode.RecordNotFound, c)

	denied, _, _ := serve(
		t,
		virtual.Capabilities{},
		virtual.AccessByResource("waf.security_events", "read"),
		fakePerms{},
	)
	_, err = denied.List(context.Background(), "ext.events", query.ListInput{Limit: 10}, rc(tenant))
	status, _ = code(t, err)
	assert.Equal(t, uint16(http.StatusForbidden), status)
}

func TestListValidatesTheRequestLikeThePostgresPlanner(t *testing.T) {
	b, repo, tenant := serve(
		t,
		virtual.Capabilities{},
		virtual.AccessByRoles("analyst"),
		fakePerms{},
	)
	for i := 0; i < 5; i++ {
		repo.Add(nil, virtual.Record{
			ID:   uuid.New(),
			Data: map[string]any{"kind": "a"},
		})
	}
	ctx, caller := context.Background(), rc(tenant, "analyst")

	res, err := b.List(ctx, "ext.events", query.ListInput{Limit: 50}, caller)
	require.NoError(t, err)
	assert.Len(t, res.Data, 3, "limit is capped by the list view")
	assert.EqualValues(t, 3, res.Page.Limit)

	_, err = b.List(ctx, "ext.events", query.ListInput{
		Limit:   5,
		Filters: [][2]string{{"secret", "x"}},
	}, caller)
	status, c := code(t, err)
	assert.Equal(t, uint16(http.StatusBadRequest), status)
	assert.Equal(
		t,
		errcode.ValidationFailed,
		c,
		"a filter the view does not list is refused, not dropped",
	)

	jql := "kind = a"
	search := "a"
	for name, in := range map[string]query.ListInput{
		"jql":    {Limit: 5, JQL: &jql},
		"search": {Limit: 5, Search: &search},
		"offset": {Limit: 5, Offset: 1},
		"total":  {Limit: 5, WithTotal: true},
	} {
		_, err = b.List(ctx, "ext.events", in, caller)
		status, c = code(t, err)
		assert.Equal(t, uint16(http.StatusBadRequest), status, name)
		assert.Equal(t, errcode.UnsupportedQuery, c, name)
	}

	_, err = b.Aggregate(ctx, "ext.events", query.AggregateSpec{}, caller)
	_, c = code(t, err)
	assert.Equal(t, errcode.UnsupportedQuery, c)
}

// readOnlyRepo hides Memory's Writer.
type readOnlyRepo struct{ virtual.Repository }

func TestWritesAreRefusedAsReadOnly(t *testing.T) {
	e, err := virtual.Declare(
		def(),
		readOnlyRepo{&virtual.Memory{}},
		virtual.AccessByRoles("analyst"),
	)
	require.NoError(t, err)
	b, err := virtual.New(fakePerms{}, e)
	require.NoError(t, err)
	tenant := uuid.NewString()
	ctx, caller := context.Background(), rc(tenant, "analyst")

	_, err = b.Create(ctx, "ext.events", action.Object{}, caller, nil)
	status, c := code(t, err)
	assert.Equal(t, uint16(http.StatusMethodNotAllowed), status)
	assert.Equal(t, errcode.ReadOnly, c)

	_, err = b.Delete(ctx, "ext.events", uuid.New(), 1, caller, nil)
	status, _ = code(t, err)
	assert.Equal(t, uint16(http.StatusMethodNotAllowed), status)

	_, err = b.Create(ctx, "nope", action.Object{}, caller, nil)
	_, c = code(t, err)
	assert.Equal(t, errcode.EntityNotFound, c)
}

func TestAWritingStoreCannotSitBehindAReadOnlyAccessOption(t *testing.T) {
	_, err := virtual.Declare(
		def(),
		&virtual.Memory{},
		virtual.AccessByResource("waf.security_events", "read"),
	)
	assert.Error(t, err)
}

func TestAccessAnyUsesTheFirstOptionThatLetsTheCallerIn(t *testing.T) {
	tenant := uuid.NewString()
	// Not allowed by the entity, allowed on one zone by the resource.
	perms := fakePerms{scope: scope.All().Limit("zone", "z1")}
	either := virtual.AccessAny(
		virtual.AccessByRoles("nobody"),
		virtual.AccessByResource("waf.security_events", "read"),
	)
	b, repo, _ := serve(t, virtual.Capabilities{}, either, perms)
	perms.allowed = true
	b2, err := virtual.New(perms, mustDeclare(t, repo, either))
	require.NoError(t, err)
	_ = b

	in, out := virtual.Record{
		ID:   uuid.New(),
		Data: map[string]any{"kind": "a"},
	}, virtual.Record{
		ID:   uuid.New(),
		Data: map[string]any{"kind": "b"},
	}
	repo.Add(map[string]string{"zone": "z1"}, in)
	repo.Add(map[string]string{"zone": "z2"}, out)
	res, err := b2.List(context.Background(), "ext.events", query.ListInput{Limit: 10}, rc(tenant))
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	assert.Equal(t, in.ID, res.Data[0].ID)

	// Nothing lets them in: still a 403.
	denied, err := virtual.New(fakePerms{}, mustDeclare(t, repo, either))
	require.NoError(t, err)
	_, err = denied.List(context.Background(), "ext.events", query.ListInput{Limit: 10}, rc(tenant))
	status, _ := code(t, err)
	assert.Equal(t, uint16(http.StatusForbidden), status)
}

func mustDeclare(t *testing.T, repo *virtual.Memory, access virtual.Access) *virtual.Entity {
	t.Helper()
	e, err := virtual.Declare(def(), readOnlyRepo{repo}, access)
	require.NoError(t, err)
	return e
}
