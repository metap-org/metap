package httpapi

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// HeaderTenantID is the header a front proxy sets after resolving the tenant from the host.
const HeaderTenantID = "X-Tenant-ID"

// requestTenant puts the tenant a request belongs to in its context: the X-Tenant-ID header when it is a valid
// id, else the deployment's default. Rows no longer name their tenant (a database holds one), so code that
// builds a token or a request context from a row reads it from here (tenantctx.From). A signed-in request's
// own tenant is its token's claim, resolved separately by authenticate.
func requestTenant(state *AppState) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tenant := state.DefaultTenant
			if id, err := uuid.Parse(r.Header.Get(HeaderTenantID)); err == nil {
				tenant = id
			}
			next.ServeHTTP(w, r.WithContext(tenantctx.With(r.Context(), tenant)))
		})
	}
}
