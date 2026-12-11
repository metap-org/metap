package web_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/web"
	"github.com/metap-org/metap/pkg/web/webtest"
	"github.com/stretchr/testify/assert"
)

type echoInput struct {
	Name string `json:"name"`
}

// Every adapter reads what it takes, answers {"data": ...}, and refuses what it cannot read.
func TestActionAdapters(t *testing.T) {
	app := webtest.New(t)
	app.Mount(func(r *web.Router, state *web.State) {
		authed := web.Authenticated(r, state)
		authed.Post(
			"/r/{id}",
			web.RecordAction(
				func(_ context.Context, _ *permission.RequestContext, id uuid.UUID) (uuid.UUID, error) {
					return id, nil
				},
			),
		)
		authed.Post(
			"/rw/{id}",
			web.RecordActionWith(
				func(_ context.Context, _ *permission.RequestContext, _ uuid.UUID, in echoInput) (string, error) {
					return in.Name, nil
				},
			),
		)
		authed.Post(
			"/c",
			web.CollectionAction(func(context.Context, *permission.RequestContext) (string, error) {
				return "", action.Forbidden("no")
			}),
		)
		authed.Post(
			"/cw",
			web.CollectionActionWith(
				func(_ context.Context, _ *permission.RequestContext, in echoInput) (string, error) {
					return in.Name, nil
				},
			),
		)
	})
	caller, id := app.As("admin"), uuid.NewString()

	assert.JSONEq(t, `{"data":"`+id+`"}`, string(caller.Post("/r/"+id, nil).Want(200).Body))
	assert.JSONEq(
		t,
		`{"data":"a"}`,
		string(caller.Post("/rw/"+id, webtest.Input("name", "a")).Want(200).Body),
	)
	assert.JSONEq(
		t,
		`{"data":"b"}`,
		string(caller.Post("/cw", webtest.Input("name", "b")).Want(200).Body),
	)
	caller.Post("/c", nil).Want(403)

	caller.Post("/r/not-an-id", nil).Want(404)
	caller.Post("/rw/not-an-id", nil).Want(404)
	for _, path := range []string{"/r/" + id, "/rw/" + id, "/c", "/cw"} {
		caller.Post(path, "{").Want(400)
	}
}
