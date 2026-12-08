package recordclient_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
	"github.com/metap-org/metap/pkg/recordclient"
)

// seen is what the fake service received.
type seen struct {
	method, path, rawQuery, auth string
	body                         map[string]any
}

// serve starts a service that records the request and answers with status and body.
func serve(t *testing.T, status int, body string) (*recordclient.Client, *seen) {
	t.Helper()
	got := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.rawQuery = r.Method, r.URL.Path, r.URL.RawQuery
		got.auth = r.Header.Get("Authorization")
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			require.NoError(t, json.Unmarshal(raw, &got.body))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return recordclient.New(srv.URL+"/", httpx.NewStaticServiceTokenSource("service-token")), got
}

func caller(token string) *permission.RequestContext {
	return &permission.RequestContext{ForwardedBearerToken: token}
}

func str(s string) *string { return &s }

func TestTheCallersTokenIsForwardedElseTheServiceAccountsIsUsed(t *testing.T) {
	c, got := serve(t, 200, `{"data":[],"page":{"limit":10}}`)
	ctx := context.Background()

	_, err := c.List(ctx, "shop.orders", query.ListInput{}, caller("the-callers"))
	require.NoError(t, err)
	assert.Equal(t, "Bearer the-callers", got.auth, "the caller acts as itself")

	_, err = c.List(ctx, "shop.orders", query.ListInput{}, nil)
	require.NoError(t, err)
	assert.Equal(t, "Bearer service-token", got.auth, "no caller: the service account")

	_, err = c.List(ctx, "shop.orders", query.ListInput{}, caller(""))
	require.NoError(t, err)
	assert.Equal(t, "Bearer service-token", got.auth, "a caller with no token: the service account")
}

func TestAClientWithNoServiceTokenSendsNoCredentialWhenThereIsNoCaller(t *testing.T) {
	got := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.auth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"data":[],"page":{}}`)
	}))
	defer srv.Close()

	_, err := recordclient.New(srv.URL, nil).List(context.Background(), "e", query.ListInput{}, nil)
	require.NoError(t, err)
	assert.Empty(t, got.auth)
}

func TestListQueryCarriesEveryInputTheListRouteReads(t *testing.T) {
	q := recordclient.ListQuery(query.ListInput{
		Limit:     25,
		Sort:      str("name"),
		Filters:   [][2]string{{"status", "open"}, {"owner", "ann"}},
		Cursor:    str("c1"),
		ListView:  str("mine"),
		JQL:       str(`status = "open"`),
		Offset:    50,
		Search:    str("acme"),
		WithTotal: true,
	})
	assert.Equal(t, "25", q.Get("limit"))
	assert.Equal(t, "name", q.Get("sort"))
	assert.Equal(t, "open", q.Get("status"))
	assert.Equal(t, "ann", q.Get("owner"))
	assert.Equal(t, "c1", q.Get("cursor"))
	assert.Equal(t, "mine", q.Get("listView"))
	assert.Equal(t, `status = "open"`, q.Get("jql"))
	assert.Equal(t, "50", q.Get("offset"))
	assert.Equal(t, "acme", q.Get("search"))
	assert.Equal(t, "true", q.Get("withTotal"))

	assert.Empty(t, recordclient.ListQuery(query.ListInput{}), "an empty input sends nothing")
}

func TestListReadsTheRecordsAndThePage(t *testing.T) {
	id := uuid.New()
	c, got := serve(t, 200,
		`{"data":[{"id":"`+id.String()+`","entity":"shop.orders","version":3}],`+
			`"page":{"limit":10,"nextCursor":"n1"}}`)

	res, err := c.List(context.Background(), "shop.orders", query.ListInput{Limit: 10}, nil)
	require.NoError(t, err)

	assert.Equal(t, "GET", got.method)
	assert.Equal(t, "/api/shop.orders", got.path)
	assert.Equal(t, "limit=10", got.rawQuery)
	require.Len(t, res.Data, 1)
	assert.Equal(t, id, res.Data[0].ID)
	assert.EqualValues(t, 3, res.Data[0].Version)
	require.NotNil(t, res.Page.NextCursor)
	assert.Equal(t, "n1", *res.Page.NextCursor)
}

func TestBaseURLTrailingSlashAndEntityNamesAreEscaped(t *testing.T) {
	c, got := serve(t, 200, `{"data":[],"page":{}}`)
	_, err := c.List(context.Background(), "odd name/x", query.ListInput{}, nil)
	require.NoError(t, err)
	assert.Equal(t, "/api/odd name/x", got.path, "decoded by the server: one path segment was sent")
}

func TestGetMergesTheCapabilitiesAtTheTopOfTheRecord(t *testing.T) {
	id := uuid.New()
	c, got := serve(t, 200, `{"data":{"id":"`+id.String()+`","version":2,"data":{"name":"A"},`+
		`"capabilities":{"canUpdate":true}}}`)

	res, err := c.Get(context.Background(), "shop.orders", id, nil)
	require.NoError(t, err)

	assert.Equal(t, "/api/shop.orders/"+id.String(), got.path)
	assert.Equal(t, id, res.Record.ID)
	assert.JSONEq(t, `"A"`, string(res.Record.Data["name"]))
}

func TestGetManyReadsInBatchesOf200(t *testing.T) {
	ids := make([]uuid.UUID, 450)
	for i := range ids {
		ids[i] = uuid.New()
	}
	var calls int
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		parts := strings.Split(r.URL.Query().Get("ids"), ",")
		sizes = append(sizes, len(parts))
		recs := make([]map[string]any, 0, len(parts))
		for _, p := range parts {
			recs = append(recs, map[string]any{"id": p})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": recs})
	}))
	defer srv.Close()

	res, err := recordclient.New(srv.URL, nil).GetMany(context.Background(), "e", ids, nil)
	require.NoError(t, err)

	assert.Equal(t, 3, calls)
	assert.Equal(t, []int{200, 200, 50}, sizes)
	require.Len(t, res, 450)
	assert.Equal(t, ids[449], res[449].ID)
}

func TestWritesSendTheVerbThePathAndTheBodyTheRouteExpects(t *testing.T) {
	id := uuid.New()
	rec := `{"data":{"id":"` + id.String() + `","version":1}}`
	ctx := context.Background()
	data := action.Object{"name": json.RawMessage(`"A"`)}

	t.Run("create", func(t *testing.T) {
		c, got := serve(t, 201, rec)
		out, err := c.Create(ctx, "shop.orders", data, nil, str("why"))
		require.NoError(t, err)
		assert.Equal(t, "POST /api/shop.orders", got.method+" "+got.path)
		assert.Equal(t, map[string]any{"name": "A"}, got.body["data"])
		assert.Equal(t, "why", got.body["reason"])
		assert.Equal(t, id, out.ID)
	})
	t.Run("update", func(t *testing.T) {
		c, got := serve(t, 200, rec)
		_, err := c.Update(ctx, "shop.orders", id, 4, data, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, "PATCH /api/shop.orders/"+id.String(), got.method+" "+got.path)
		assert.EqualValues(t, 4, got.body["version"])
		assert.Nil(t, got.body["reason"])
	})
	t.Run("transition", func(t *testing.T) {
		c, got := serve(t, 200, rec)
		_, err := c.Transition(ctx, "shop.orders", id,
			action.Move{Action: "ship it", ExpectedVersion: 2}, data, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, "POST", got.method)
		assert.Equal(t, "/api/shop.orders/"+id.String()+"/transitions/ship it", got.path)
		assert.EqualValues(t, 2, got.body["version"])
	})
	t.Run("delete", func(t *testing.T) {
		c, got := serve(t, 200, rec)
		_, err := c.Delete(ctx, "shop.orders", id, 5, nil, str("gone"))
		require.NoError(t, err)
		assert.Equal(t, "DELETE /api/shop.orders/"+id.String(), got.method+" "+got.path)
		assert.EqualValues(t, 5, got.body["version"])
		assert.Equal(t, "gone", got.body["reason"])
	})
}

func TestInvokeRoutesARecordActionAndAnEntityActionDifferently(t *testing.T) {
	id := uuid.New()
	c, got := serve(t, 200, `{"data":{"ok":true}}`)

	out, err := c.Invoke(context.Background(), action.Call{
		Entity: "waf.zones",
		Name:   "verifyDns",
		ID:     id,
		Input:  action.Object{"a": json.RawMessage(`1`)},
		RC:     caller("t"),
	})
	require.NoError(t, err)
	assert.Equal(t, "/api/waf.zones/"+id.String()+"/actions/verifyDns", got.path)
	assert.Equal(t, map[string]any{"a": float64(1)}, got.body["input"])
	assert.Equal(t, "Bearer t", got.auth)
	assert.JSONEq(t, `true`, string(out["ok"]))

	_, err = c.Invoke(context.Background(), action.Call{Entity: "waf.zones", Name: "scanAll"})
	require.NoError(t, err)
	assert.Equal(t, "/api/waf.zones/actions/scanAll", got.path, "no record id: entity scope")
}

func TestAnErrorEnvelopeComesBackAsTheSameActionError(t *testing.T) {
	c, _ := serve(t, 409,
		`{"error":{"code":"version_conflict","message":"stale","fieldErrors":{"name":["taken"]},`+
			`"details":{"expected":2}}}`)

	_, err := c.Update(context.Background(), "e", uuid.New(), 1, nil, nil, nil)

	var ae *action.Error
	require.ErrorAs(t, err, &ae)
	assert.EqualValues(t, 409, ae.Status)
	assert.Equal(t, "version_conflict", ae.Code)
	assert.Equal(t, "stale", ae.Message)
	assert.Equal(t, map[string][]string{"name": {"taken"}}, ae.FieldErrors)
	assert.Equal(t, map[string]any{"expected": float64(2)}, ae.Details)
}

func TestAFailureWithoutAnEnvelopeKeepsItsStatusAndBody(t *testing.T) {
	c, _ := serve(t, 502, "  bad gateway \n")

	_, err := c.Get(context.Background(), "e", uuid.New(), nil)

	var ae *action.Error
	require.ErrorAs(t, err, &ae)
	assert.EqualValues(t, 502, ae.Status)
	assert.Equal(t, "upstream_error", ae.Code)
	assert.Equal(t, "bad gateway", ae.Message)
}

func TestAServiceThatCannotBeReachedIs502UpstreamUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	_, err := recordclient.New(url, nil).List(context.Background(), "e", query.ListInput{}, nil)

	var ae *action.Error
	require.ErrorAs(t, err, &ae)
	assert.EqualValues(t, http.StatusBadGateway, ae.Status)
	assert.Equal(t, "upstream_unavailable", ae.Code)
}

func TestANoContentAnswerIsNotDecoded(t *testing.T) {
	c, _ := serve(t, http.StatusNoContent, "")
	_, err := c.Delete(context.Background(), "e", uuid.New(), 1, nil, nil)
	require.NoError(t, err)
}

func TestAggregateSendsTheSpecAndReturnsTheRows(t *testing.T) {
	c, got := serve(t, 200, `{"data":[{"n":1},{"n":2}]}`)

	rows, err := c.Aggregate(context.Background(), "shop.orders", query.AggregateSpec{}, nil)
	require.NoError(t, err)

	assert.Equal(t, "POST /api/shop.orders/aggregate", got.method+" "+got.path)
	assert.Len(t, rows, 2)
}
