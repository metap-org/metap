package web

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/permission"
)

// The handlers of a service's own actions: a service method in, an http.HandlerFunc out. Each reads
// the record id and the input, calls the method as the caller, and answers {"data": out} or the
// error envelope, so a service writes and tests no handler:
//
//	may(name).Post("/api/x/{id}/actions/verify", web.RecordAction(svc.Verify))
//
// Anything these do not fit is an ordinary handler.

// RecordAction is an action on one record that takes no input.
func RecordAction[Out any](
	fn func(ctx context.Context, who *permission.RequestContext, id uuid.UUID) (Out, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := RecordID(w, r)
		if !ok || !DecodeActionInput(w, r, nil) {
			return
		}
		out, err := fn(r.Context(), RC(r), id)
		Respond(w, http.StatusOK, out, err)
	}
}

// RecordActionWith is an action on one record with an input.
func RecordActionWith[In, Out any](
	fn func(ctx context.Context, who *permission.RequestContext, id uuid.UUID, in In) (Out, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := RecordID(w, r)
		var in In
		if !ok || !DecodeActionInput(w, r, &in) {
			return
		}
		out, err := fn(r.Context(), RC(r), id, in)
		Respond(w, http.StatusOK, out, err)
	}
}

// CollectionAction is an action on the entity as a whole that takes no input.
func CollectionAction[Out any](
	fn func(ctx context.Context, who *permission.RequestContext) (Out, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !DecodeActionInput(w, r, nil) {
			return
		}
		out, err := fn(r.Context(), RC(r))
		Respond(w, http.StatusOK, out, err)
	}
}

// CollectionActionWith is an action on the entity as a whole with an input.
func CollectionActionWith[In, Out any](
	fn func(ctx context.Context, who *permission.RequestContext, in In) (Out, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in In
		if !DecodeActionInput(w, r, &in) {
			return
		}
		out, err := fn(r.Context(), RC(r), in)
		Respond(w, http.StatusOK, out, err)
	}
}
