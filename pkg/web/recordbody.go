package web

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/crud"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// What a handler written for one entity needs of the record routes' own protocol, so that the
// portal sends what it always sent.

// WriteBody is the body of a record write: create, update and workflow move all take it (Version
// is ignored on create).
type WriteBody struct {
	Version int32           `json:"version"`
	Data    crud.JsonObject `json:"data"`
	Reason  *string         `json:"reason,omitempty"`
}

// DeleteBody is the body of a record delete.
type DeleteBody struct {
	Version int32   `json:"version"`
	Reason  *string `json:"reason,omitempty"`
}

// RecordID reads {id}; a malformed one is a record that does not exist (404 record_not_found, already
// written when ok is false).
func RecordID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		WriteServiceError(w, http.StatusNotFound, errcode.RecordNotFound, "", nil)
		return uuid.Nil, false
	}
	return id, true
}

// Respond writes {"data": out} with status, or err in the standard error envelope.
func Respond(w http.ResponseWriter, status int, out any, err error) {
	if err != nil {
		WriteCrudError(w, err)
		return
	}
	WriteJSON(w, status, map[string]any{"data": out})
}
