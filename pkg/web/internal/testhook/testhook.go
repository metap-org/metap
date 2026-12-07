// Package testhook is how pkg/web/webtest puts in-memory pieces into a web.State. It is internal,
// so no service can replace how its callers are authenticated.
package testhook

import (
	"net/http"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/permission"
)

// Fakes is what stands in for the database. Caller returns nil for a request that is not signed in.
type Fakes struct {
	Caller  func(*http.Request) *permission.RequestContext
	Records action.Backend
	Sink    action.Sink
	Locks   action.Locker
}

// Install is set by package web; state is a *web.State.
var Install func(state any, fakes Fakes)
