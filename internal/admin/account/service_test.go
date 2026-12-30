package account

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
)

type fakeStore struct {
	members map[uuid.UUID]*identity.Member
	tenants map[uuid.UUID][]identity.Membership
	noIdent bool
	onScope map[permission.ScopeRef][]uuid.UUID
}

var _ AccountRepository = (*fakeStore)(nil)

func (f *fakeStore) Member(_ context.Context, _, id uuid.UUID) (*identity.Member, error) {
	if m, ok := f.members[id]; ok {
		return m, nil
	}
	return nil, identity.ErrNotFound
}
func (f *fakeStore) Rename(_ context.Context, _, id uuid.UUID, name string) error {
	m, ok := f.members[id]
	if !ok {
		return identity.ErrNotFound
	}
	m.DisplayName = name
	return nil
}
func (f *fakeStore) AccountOf(_ context.Context, _, member uuid.UUID) (uuid.UUID, error) {
	if f.noIdent {
		return uuid.Nil, identity.ErrNotFound
	}
	return f.members[member].AccountID, nil
}

func (f *fakeStore) Memberships(
	_ context.Context,
	person uuid.UUID,
) ([]identity.Membership, error) {
	return f.tenants[person], nil
}

func (f *fakeStore) Members(
	_ context.Context,
	_ uuid.UUID,
	q identity.ListQuery,
) ([]identity.Member, int, error) {
	var out []identity.Member
	for _, m := range f.members {
		if m.Status == q.Status && (q.IDs == nil || slices.Contains(q.IDs, m.ID)) {
			out = append(out, *m)
		}
	}
	end := min(q.Offset+q.Limit, len(out))
	if q.Offset >= len(out) {
		return nil, len(out), nil
	}
	return out[q.Offset:end], len(out), nil
}

func (f *fakeStore) OnScopes(
	_ context.Context,
	_ uuid.UUID,
	scopes []permission.ScopeRef,
) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, s := range scopes {
		out = append(out, f.onScope[s]...)
	}
	return out, nil
}

type world struct {
	svc          *Service
	store        *fakeStore
	tenant, self uuid.UUID
}

func newWorld() *world {
	w := &world{
		store: &fakeStore{
			members: map[uuid.UUID]*identity.Member{},
			tenants: map[uuid.UUID][]identity.Membership{},
		},
		tenant: uuid.New(),
		self:   uuid.New(),
	}
	w.store.members[w.self] = &identity.Member{
		ID:          w.self,
		AccountID:   uuid.New(),
		Email:       "me@acme.io",
		DisplayName: "Me",
		Status:      identity.StatusActive,
	}
	w.svc = New(w.store)
	return w
}

func (w *world) ctx() context.Context {
	return kernel.WithCaller(context.Background(), &permission.RequestContext{
		TenantID: w.tenant.String(),
		UserID:   w.self.String(),
		Roles:    []string{"viewer"},
		HasRoles: true,
	})
}

func TestAnyoneSignedInMaySeeAndRenameThemselves(t *testing.T) {
	w := newWorld()
	me, err := w.svc.Get(w.ctx(), &kernel.Empty{})
	require.NoError(t, err)
	assert.Equal(t, "me@acme.io", me.Email)
	assert.Equal(t, []string{"viewer"}, me.Roles)

	me, err = w.svc.UpdateProfile(w.ctx(), &UpdateProfileRequest{DisplayName: "Mia"})
	require.NoError(t, err)
	assert.Equal(t, "Mia", me.DisplayName)

	_, err = w.svc.Get(context.Background(), &kernel.Empty{})
	var se *action.Error
	require.True(t, errors.As(err, &se))
	assert.EqualValues(t, http.StatusUnauthorized, se.Status, "no caller")
}

func TestASubjectWithoutAMemberRowStillGetsAnswer(t *testing.T) {
	w := newWorld()
	delete(w.store.members, w.self)
	me, err := w.svc.Get(w.ctx(), &kernel.Empty{})
	require.NoError(t, err, "a token for something that is not a person (a service) has no row")
	assert.Empty(t, me.Email)
	assert.Equal(t, w.self.String(), me.UserId)
}

func TestTenantUsersPagesAndHonoursTheLimit(t *testing.T) {
	w := newWorld()
	for i := 0; i < identity.MaxListLimit+10; i++ {
		id := uuid.New()
		w.store.members[id] = &identity.Member{
			ID:     id,
			Email:  "u@acme.io",
			Status: identity.StatusActive,
		}
	}
	all, err := w.svc.ListTenantUsers(w.ctx(), &ListTenantUsersRequest{})
	require.NoError(t, err)
	assert.Len(t, all.Users, identity.MaxListLimit+11, "every page is walked")
	few, err := w.svc.ListTenantUsers(w.ctx(), &ListTenantUsersRequest{Limit: 5})
	require.NoError(t, err)
	assert.Len(t, few.Users, 5)
}

// One customer's people are not shown to another's: without a tenant-wide role a caller sees
// themselves and the people in the scopes the product names.
func TestTenantUsersShowsOnlyThePeopleOfTheCallersScopes(t *testing.T) {
	w := newWorld()
	add := func(email string) uuid.UUID {
		id := uuid.New()
		w.store.members[id] = &identity.Member{
			ID:     id,
			Email:  email,
			Status: identity.StatusActive,
		}
		return id
	}
	mate := add("mate@acme.io")
	add("other@rival.io")
	acme := permission.ScopeRef{
		Type: "account",
		ID:   "acme",
	}
	w.store.onScope = map[permission.ScopeRef][]uuid.UUID{acme: {w.self, mate}}
	var hookErr error
	w.svc.WithPeopleScopes(
		func(context.Context, *permission.RequestContext) ([]permission.ScopeRef, error) {
			return []permission.ScopeRef{acme}, hookErr
		},
	)
	list := func(roles []string, scoped ...permission.ScopedRole) ([]string, error) {
		ctx := kernel.WithCaller(context.Background(), &permission.RequestContext{
			TenantID:    w.tenant.String(),
			UserID:      w.self.String(),
			Roles:       roles,
			HasRoles:    true,
			ScopedRoles: scoped,
		})
		res, err := w.svc.ListTenantUsers(ctx, &ListTenantUsersRequest{})
		if err != nil {
			return nil, err
		}
		var emails []string
		for _, u := range res.Users {
			emails = append(emails, u.Email)
		}
		return emails, nil
	}
	inAcme := permission.ScopedRole{
		Role:      "viewer",
		ScopeType: acme.Type,
		ScopeID:   acme.ID,
	}

	got, err := list(nil, inAcme)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"me@acme.io", "mate@acme.io"}, got)
	got, err = list(nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"me@acme.io"}, got, "no role anywhere")
	got, err = list([]string{"viewer"}, inAcme)
	require.NoError(t, err)
	assert.Len(t, got, 3, "a tenant-wide role sees everyone")

	hookErr = errors.New("no database")
	_, err = list(nil, inAcme)
	require.ErrorIs(t, err, hookErr, "never the whole list instead")
}
