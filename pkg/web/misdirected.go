package web

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/tenancy"
)

// HeaderTenantElsewhere names the tenant that a request is for when other processes serve it. The status is 421.
const HeaderTenantElsewhere = "X-Tenant-Elsewhere"

// misdirected turns every refusal that comes from a tenant being elsewhere into a 421, whatever the handler made
// of it: a sign-in would say that the password is wrong. Nothing was done, so a proxy can send the request again.
func misdirected(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, elsewhere := tenancy.WatchElsewhere(r.Context())
		next.ServeHTTP(&misdirectedWriter{
			ResponseWriter: w,
			elsewhere:      elsewhere,
		}, r.WithContext(ctx))
	})
}

type misdirectedWriter struct {
	http.ResponseWriter
	elsewhere func() uuid.UUID
	wrote     bool
}

func (w *misdirectedWriter) WriteHeader(status int) {
	if !w.wrote && status >= http.StatusBadRequest {
		if tenant := w.elsewhere(); tenant != uuid.Nil {
			w.Header().Set(HeaderTenantElsewhere, tenant.String())
			status = http.StatusMisdirectedRequest
		}
	}
	// 1xx come before the answer.
	w.wrote = w.wrote || status >= http.StatusOK
	w.ResponseWriter.WriteHeader(status)
}

func (w *misdirectedWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *misdirectedWriter) Flush() {
	w.wrote = true
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *misdirectedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
