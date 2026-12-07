// Package webtest serves a service's own routes with everything behind them in memory, so one unit
// test covers a route, who may call it, its handler and its service:
//
//	app := webtest.New(t, entities.ZoneEntity())
//	app.Mount(zone.Routes(...))
//	app.Records.Store(model.Zones, id, map[string]any{"status": "active"})
//	res := app.As("viewer").Post("/api/waf.zones/"+id.String()+"/actions/run", nil)
//	assert.Equal(t, 403, res.Status)
//
// Permissions are metap's real rules over the policies the test allows. Sign-in is not exercised:
// the caller is whoever As says.
package webtest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/action/actiontest"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/permissiontest"
	"github.com/metap-org/metap/pkg/web"
	"github.com/metap-org/metap/pkg/web/internal/testhook"
)

// App is one service under test.
type App struct {
	State    *web.State
	Records  *actiontest.Records
	Sink     *actiontest.Sink
	Locks    *actiontest.Locker
	Policies *permissiontest.Store
	// Tenant is the tenant of every caller.
	Tenant uuid.UUID

	t      testing.TB
	router *web.Router
}

type callerKey struct{}

// New builds an App that knows entities.
func New(t testing.TB, entities ...metadata.EntityDefinition) *App {
	t.Helper()
	registry := metadata.NewMetadataRegistry()
	for _, e := range entities {
		if err := registry.Register(e); err != nil {
			t.Fatalf("webtest: registering %s: %v", e.Name, err)
		}
	}
	current := &atomic.Pointer[metadata.MetadataRegistry]{}
	current.Store(registry)

	a := &App{
		Records:  &actiontest.Records{},
		Sink:     &actiontest.Sink{},
		Locks:    &actiontest.Locker{},
		Policies: &permissiontest.Store{},
		Tenant:   uuid.New(),
		t:        t,
		router:   router.New(),
	}
	a.State = &web.State{
		MetadataBase: registry,
		Metadata:     current,
		Permissions:  permission.NewPermissionService(a.Policies),
	}
	testhook.Install(a.State, testhook.Fakes{
		Records: a.Records,
		Sink:    a.Sink,
		Locks:   a.Locks,
		Caller: func(r *http.Request) *permission.RequestContext {
			rc, _ := r.Context().Value(callerKey{}).(*permission.RequestContext)
			return rc
		},
	})
	return a
}

// Mount adds routes, as the service's main does.
func (a *App) Mount(mounts ...web.Mount) {
	for _, m := range mounts {
		m(a.router, a.State)
	}
}

// Caller is a signed-in member holding roles.
func (a *App) Caller(roles ...string) *permission.RequestContext {
	return &permission.RequestContext{
		TenantID: a.Tenant.String(),
		UserID:   uuid.NewString(),
		Roles:    roles,
		HasRoles: true,
	}
}

// As calls the API as a new member holding roles.
func (a *App) As(roles ...string) Client {
	return Client{
		app:    a,
		caller: a.Caller(roles...),
	}
}

// Anonymous calls the API without signing in.
func (a *App) Anonymous() Client { return Client{app: a} }

// Client makes requests as one caller.
type Client struct {
	app    *App
	caller *permission.RequestContext
}

func (c Client) Get(path string) Response             { return c.Do(http.MethodGet, path, nil) }
func (c Client) Post(path string, body any) Response  { return c.Do(http.MethodPost, path, body) }
func (c Client) Patch(path string, body any) Response { return c.Do(http.MethodPatch, path, body) }

func (c Client) Delete(
	path string,
	body any,
) Response {
	return c.Do(http.MethodDelete, path, body)
}

// Do sends one request. A string body is sent as it is (for malformed input); anything else as JSON.
func (c Client) Do(method, path string, body any) Response {
	c.app.t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = bytes.NewBufferString(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			c.app.t.Fatalf("webtest: encoding the body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.caller != nil {
		req = req.WithContext(context.WithValue(req.Context(), callerKey{}, c.caller))
	}
	rec := httptest.NewRecorder()
	c.app.router.ServeHTTP(rec, req)
	return Response{
		Status: rec.Code,
		Body:   rec.Body.Bytes(),
		t:      c.app.t,
	}
}

// Response is what came back.
type Response struct {
	Status int
	Body   []byte
	t      testing.TB
}

// ErrorCode is the code of an error answer, "" when it is not one.
func (r Response) ErrorCode() string {
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &out)
	return out.Error.Code
}

// Decode reads the answer into v.
func (r Response) Decode(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("webtest: decoding %q: %v", r.Body, err)
	}
}
