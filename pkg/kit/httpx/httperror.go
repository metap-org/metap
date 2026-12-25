package httpx

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// The {"error":{"code":...,"message":...}} response shape every metap-go service returns on
// failure.

// internalErrorBody is the 500 body when nothing better can be written. Built from the constant,
// not spelled inside a string literal (it once read `"code":errcode.InternalError` verbatim —
// invalid JSON whose code was the Go identifier).
var internalErrorBody = []byte(
	`{"error":{"code":"` + errcode.InternalError + `","message":"Internal server error."}}`,
)

func defaultMessage(errorCode string) string {
	switch errorCode {
	case "entity_not_found":
		return "Entity not found."
	case errcode.Forbidden:
		return "You do not have permission to perform this action."
	case errcode.ValidationFailed:
		return "Request validation failed."
	case "insert_failed":
		return "Failed to create the record."
	case errcode.RecordNotFound:
		return "Record not found."
	case errcode.VersionConflict:
		return "The record was modified by someone else. Reload and try again."
	case "no_workflow":
		return "This entity has no workflow."
	case "invalid_transition":
		return "This transition is not valid from the record's current state."
	case "guard_failed":
		return "This transition is not allowed."
	case "invalid_cursor":
		return "The pagination cursor is invalid."
	default:
		return "Request failed."
	}
}

// ErrorBody is the one error shape every service returns: {"error":{"code":...,"message":...}}.
// Exported so middleware (e.g. RequestContext) can inject the request/trace ids into it before it
// reaches the client.
type ErrorBody struct {
	Status      int                 `json:"-"`
	Code        string              `json:"code"`
	Message     string              `json:"message"`
	FieldErrors map[string][]string `json:"fieldErrors,omitempty"`
	// Details is structured data about the failure for a client that renders it itself (a failed
	// guard's field/op/expected/actual).
	Details   map[string]any `json:"details,omitempty"`
	RequestID string         `json:"requestId,omitempty"`
	TraceID   string         `json:"traceId,omitempty"`
}

func (b ErrorBody) MarshalEnvelope() []byte {
	out, err := json.Marshal(map[string]ErrorBody{"error": b})
	if err != nil {
		// b is always a plain, already-valid-UTF8 struct of strings/maps — this cannot fail in
		// practice; fall back to an empty object rather than panicking a request handler.
		return internalErrorBody
	}
	return out
}

// BuildServiceError constructs the error body for a known, expected failure. message == "" uses the
// code's default message.
func BuildServiceError(
	status int,
	errorCode string,
	message string,
	fieldErrors map[string][]string,
) ErrorBody {
	if message == "" {
		message = defaultMessage(errorCode)
	}
	return ErrorBody{
		Status:      status,
		Code:        errorCode,
		Message:     message,
		FieldErrors: fieldErrors,
	}
}

// ServiceErrorResponse writes a known, expected failure directly to w.
func ServiceErrorResponse(
	w http.ResponseWriter,
	status int,
	errorCode string,
	message string,
	fieldErrors map[string][]string,
) {
	WriteErrorBody(w, BuildServiceError(status, errorCode, message, fieldErrors))
}

// WriteErrorBody writes a built ErrorBody (e.g. one with Details set) as the standard envelope.
func WriteErrorBody(w http.ResponseWriter, body ErrorBody) {
	w.Header().Set(standard.HeaderContentType, standard.MediaTypeJSON)
	w.WriteHeader(body.Status)
	_, _ = w.Write(body.MarshalEnvelope())
}

// LogInternalError logs an error that the client only hears of as "internal", with the id of the request that the
// client has too.
func LogInternalError(requestID string, err error) {
	slog.Error("internal error", standard.LogRequestID, requestID, standard.LogError, err)
}

// requestOf is the id of the request that w answers, if RequestContext is around the handler.
func requestOf(w http.ResponseWriter) string {
	for {
		if found, ok := w.(*requestContextWriter); ok {
			return found.requestID
		}
		inner, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return "unknown"
		}
		w = inner.Unwrap()
	}
}

// InternalErrorResponse logs the real error and writes a body that hides its details from the
// client.
func InternalErrorResponse(w http.ResponseWriter, err error) {
	LogInternalError(requestOf(w), err)
	w.Header().Set(standard.HeaderContentType, standard.MediaTypeJSON)
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write(internalErrorBody)
}
