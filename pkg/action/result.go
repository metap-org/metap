package action

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/metap-org/metap/pkg/kit/errcode"
)

// PageInfo is the pagination state List returns alongside its records.
type PageInfo struct {
	Limit      int64   `json:"limit"`
	NextCursor *string `json:"nextCursor,omitempty"`
	// Offset is the number of rows skipped (numbered paging); Total is the count of rows matching
	// the filters, set only when the caller asked for it and did not page by cursor.
	Offset int64  `json:"offset,omitempty"`
	Total  *int64 `json:"total,omitempty"`
}

// EntityCapabilities: entity-level permission, the same checks the write path makes first.
type EntityCapabilities struct {
	CanCreate bool `json:"canCreate"`
	CanUpdate bool `json:"canUpdate"`
	CanDelete bool `json:"canDelete"`
}

// ListResult is what List returns: one page of records and where the next one starts.
type ListResult struct {
	// Capabilities is what this caller may do with the entity as a whole (entity-level policy
	// only; per-record answers stay on Get), so a UI can hide "New"/"Delete" before any row exists.
	Capabilities EntityCapabilities
	Data         []Record
	Page         PageInfo
}

// Error is a failure the caller can act on: an HTTP status, a stable machine-readable code, an optional human message and optional per-field
// errors. Every Service/Backend method returns it as the error of its (T, error)
// result, so a transport maps it once (errors.As) and a plain error — a database or network
// failure — stays a plain error, an internal one.
type Error struct {
	Status      uint16
	Code        string
	Message     string
	FieldErrors map[string][]string
	// Details is structured data about the failure for a client that renders it itself (a failed
	// guard's field, operator, expected and actual values); carried as extensions.details.
	Details map[string]any
}

func (e *Error) Error() string {
	msg := e.Code
	if e.Message != "" {
		msg = e.Code + ": " + e.Message
	}
	if len(e.FieldErrors) > 0 {
		msg = fmt.Sprintf("%s (field errors: %v)", msg, e.FieldErrors)
	}
	return fmt.Sprintf("%d %s", e.Status, msg)
}

// NewError builds an Error with a status, a code and an optional human message. Prefer the shortcuts
// below where one fits.
func NewError(status uint16, code, message string) *Error {
	return &Error{
		Status:  status,
		Code:    code,
		Message: message,
	}
}

// WithFields adds per-field errors (for a client that places them next to the fields).
func (e *Error) WithFields(fieldErrors map[string][]string) *Error {
	e.FieldErrors = fieldErrors
	return e
}

// Invalid refuses one field's value: 422 validation_failed.
func Invalid(field, message string) *Error {
	return InvalidFields(map[string][]string{field: {message}})
}

// InvalidFields refuses several fields at once: 422 validation_failed.
func InvalidFields(fieldErrors map[string][]string) *Error {
	return NewError(
		http.StatusUnprocessableEntity,
		errcode.ValidationFailed,
		"",
	).WithFields(fieldErrors)
}

// BadRequest refuses a request that cannot be read or makes no sense: 400 validation_failed.
func BadRequest(message string) *Error {
	return NewError(http.StatusBadRequest, errcode.ValidationFailed, message)
}

// Forbidden says the caller may not do this: 403 forbidden.
func Forbidden(message string) *Error {
	return NewError(http.StatusForbidden, errcode.Forbidden, message)
}

// NotFound says the record is not there (or not the caller's to see): 404 record_not_found.
func NotFound(message string) *Error {
	return NewError(http.StatusNotFound, errcode.RecordNotFound, message)
}

// Conflict says the state does not allow it now: 409 with the code naming why.
func Conflict(code, message string) *Error {
	return NewError(http.StatusConflict, code, message)
}

// AsError reports whether err is (or wraps) a ServiceError.
func AsError(err error) (*Error, bool) {
	var se *Error
	if errors.As(err, &se) {
		return se, true
	}
	return nil, false
}
