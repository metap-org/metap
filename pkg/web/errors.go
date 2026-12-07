package web

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/tenancy"
)

// Error answers err, and is the one way a handler writes a failure:
//
//   - an *action.Error keeps its status, code, message, field errors and details in the standard
//     {"error":{...}} envelope (build one with action.Invalid, Forbidden, NotFound, Conflict or NewError);
//   - a tenant that is suspended, migrating or gone (tenancy.RouterError) answers with that;
//   - anything else is logged and answered as an internal error, saying nothing about it.
func Error(w http.ResponseWriter, err error) {
	if se, ok := action.AsError(err); ok {
		body := httpx.BuildServiceError(int(se.Status), se.Code, se.Message, se.FieldErrors)
		body.Details = se.Details
		httpx.WriteErrorBody(w, body)
		return
	}
	var routerErr *tenancy.RouterError
	if errors.As(err, &routerErr) {
		switch routerErr.Kind {
		case tenancy.ErrTenantSuspended, tenancy.ErrTenantExpired:
			Error(w, action.NewError(http.StatusForbidden, "tenant_unavailable", ""))
			return
		case tenancy.ErrTenantMigrating, tenancy.ErrTenantProvisioning:
			Error(w, action.NewError(http.StatusServiceUnavailable, "tenant_unavailable", ""))
			return
		case tenancy.ErrTenantDeleted:
			Error(w, action.NewError(http.StatusNotFound, "tenant_not_found", ""))
			return
		}
	}
	httpx.InternalErrorResponse(w, err)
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
		Error(
			w,
			action.NewError(
				http.StatusRequestEntityTooLarge,
				errcode.PayloadTooLarge,
				"Request body is too large.",
			),
		)
	default:
		Error(w, action.BadRequest("Invalid request body."))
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
