package webtest

import (
	"slices"
	"strings"

	"github.com/google/uuid"
)

// AssertProtected calls every mounted route twice and fails the test unless it refuses both a
// caller who is not signed in (401) and a member who holds no role (403). openToMembers names the
// patterns ("POST /api/x/actions/y") that any member may call on purpose.
func (a *App) AssertProtected(openToMembers ...string) {
	a.t.Helper()
	routes := a.router.Routes()
	if len(routes) == 0 {
		a.t.Errorf("webtest: no routes are mounted")
	}
	for _, route := range routes {
		method, path, _ := strings.Cut(route.Pattern, " ")
		path = strings.NewReplacer("{id}", uuid.NewString(), "{action}", "any").Replace(path)
		if got := a.Anonymous().Do(method, path, nil).Status; got != 401 {
			a.t.Errorf("%s: a caller who is not signed in got %d, want 401", route.Pattern, got)
		}
		if slices.Contains(openToMembers, route.Pattern) {
			continue
		}
		if got := a.As().Do(method, path, nil).Status; got != 403 {
			a.t.Errorf("%s: a member without a role got %d, want 403", route.Pattern, got)
		}
	}
}
