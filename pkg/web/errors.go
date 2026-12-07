package web

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/crud"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/tenancy"
)

// WriteServiceError and WriteInternalError are thin call-site conveniences over
// httpx.ServiceErrorResponse/InternalErrorResponse.
func WriteServiceError(w http.ResponseWriter, status int, errorCode, message string, fieldErrors map[string][]string) {
	httpx.ServiceErrorResponse(w, status, errorCode, message, fieldErrors)
}

func WriteInternalError(w http.ResponseWriter, err error) {
	httpx.InternalErrorResponse(w, err)
}

// WriteRouterUnavailable maps a tenancy.Router.Begin failure to an HTTP response — same mapping
// crud's own routerUnavailable helper uses internally for CrudService's own calls; this is for
// a route handler that calls Router.Begin directly.
func WriteRouterUnavailable(w http.ResponseWriter, err error) {
	var routerErr *tenancy.RouterError
	if !errors.As(err, &routerErr) {
		WriteInternalError(w, err)
		return
	}
	switch routerErr.Kind {
	case tenancy.ErrTenantSuspended, tenancy.ErrTenantExpired:
		WriteServiceError(w, http.StatusForbidden, "tenant_unavailable", "", nil)
	case tenancy.ErrTenantMigrating, tenancy.ErrTenantProvisioning:
		WriteServiceError(w, http.StatusServiceUnavailable, "tenant_unavailable", "", nil)
	case tenancy.ErrTenantDeleted:
		WriteServiceError(w, http.StatusNotFound, "tenant_not_found", "", nil)
	default:
		WriteInternalError(w, err)
	}
}

// WriteCrudError answers a CrudService/RecordBackend failure: a *crud.ServiceError keeps its
// status, code, message and field errors in the standard envelope; anything else is logged and
// answered as an internal error (RouterError first — an expected tenant-lifecycle state).
func WriteCrudError(w http.ResponseWriter, err error) {
	if se, ok := crud.AsServiceError(err); ok {
		body := httpx.BuildServiceError(int(se.Status), se.Code, se.Message, se.FieldErrors)
		body.Details = se.Details
		httpx.WriteErrorBody(w, body)
		return
	}
	WriteInternalError(w, err)
}

// DecodeJSONBody decodes the request's JSON body into dst, bounded by httpx.DefaultMaxBodyBytes, and
// writes the failure response itself (413 payload_too_large, or 400 validation_failed). It reports
// whether the handler may continue. Every handler that takes a JSON body uses it, so no route reads an
// unbounded body or swallows a decode error.
func DecodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	err := httpx.DecodeJSON(w, r, dst, 0)
	switch {
	case err == nil:
		return true
	case errors.Is(err, httpx.ErrBodyTooLarge):
		WriteServiceError(w, http.StatusRequestEntityTooLarge, errcode.PayloadTooLarge, "Request body is too large.", nil)
	default:
		WriteServiceError(w, http.StatusBadRequest, errcode.ValidationFailed, "Invalid request body.", nil)
	}
	return false
}

// ParseOptionalUUID is nil for "" or a malformed id.
func ParseOptionalUUID(s string) *uuid.UUID {
	id, err := uuid.Parse(s)
	if s == "" || err != nil {
		return nil
	}
	return &id
}
