package webtest_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/web"
	"github.com/metap-org/metap/pkg/web/webtest"
	"github.com/stretchr/testify/assert"
)

const widgets = "demo.widgets"

func widgetApp(t *testing.T) (*webtest.App, uuid.UUID) {
	app := webtest.New(t, metadata.EntityDefinition{
		Name:      widgets,
		Label:     "Widgets",
		TableName: "widgets",
		Fields:    []metadata.EntityField{{Name: "name", Label: "Name", Kind: metadata.KindString}},
	})
	app.Mount(func(r *web.Router, state *web.State) {
		web.RecordRoutes(web.Authenticated(r, state), state, widgets)
	})
	id := uuid.New()
	app.Records.Store(widgets, id, map[string]any{"name": "a"})
	return app, id
}

// The real permission rules run: nobody without a sign-in, only an allowed role, always an admin.
func TestWhoMayRead(t *testing.T) {
	app, id := widgetApp(t)
	path := "/api/" + widgets + "/" + id.String()

	assert.Equal(t, 401, app.Anonymous().Get(path).Status)
	assert.Equal(t, 403, app.As("viewer").Get(path).Status)
	assert.Equal(t, 200, app.As("admin").Get(path).Status)

	app.Policies.Allow("viewer", widgets, "read")
	res := app.As("viewer").Get(path)
	assert.Equal(t, 200, res.Status, string(res.Body))
}

func TestAFailureBehindTheRouteReachesTheAnswer(t *testing.T) {
	app, id := widgetApp(t)
	app.Records.FailRead = func(string, string) error { return errors.New("boom") }
	assert.Equal(t, 500, app.As("admin").Get("/api/"+widgets+"/"+id.String()).Status)

	app.Policies.Err = errors.New("boom")
	assert.Equal(t, 500, app.As("viewer").Get("/api/"+widgets).Status)
}
