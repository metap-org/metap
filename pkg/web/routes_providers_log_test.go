package web

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/metap-org/metap/pkg/tenancy"
)

func TestAClosedWorkspaceIsNoErrorOfTheService(t *testing.T) {
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	for _, c := range []struct {
		err    error
		code   string
		logged bool
	}{
		{&tenancy.RouterError{Kind: tenancy.ErrTenantSuspended}, "tenant_unavailable", false},
		{fmt.Errorf("x: %w", &tenancy.RouterError{Kind: tenancy.ErrTenantDeleted}), "tenant_not_found", false},
		{errors.New("no connection"), "sso_failed", true},
	} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		answer := httptest.NewRecorder()
		toLogin(answer, httptest.NewRequest("GET", "/auth/with/accounts/start", nil), c.err)
		if got := answer.Header().Get("Location"); got != "/login?error="+c.code {
			t.Errorf("%v: %s", c.err, got)
		}
		if logged := log.Len() > 0; logged != c.logged {
			t.Errorf("%v: logged %q", c.err, log.String())
		}
	}
}
