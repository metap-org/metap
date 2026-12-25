// Package attachmentroutes is the optional record attachment endpoints (/api/{entity}/{id}/attachments*) route group,
// mounted with web.BuildRouter(state, cors, attachmentroutes.Mount, ...). It lives outside package
// httpapi so a service that doesn't serve it doesn't link its dependencies.
// Generic /api/{entity}/{id}/attachments* — file attachments for any entity, any app,
// parameterized by :entity the same way /api/{entity}/{id}/transitions/{action} already is.
// Always mounted regardless of whether AppState.ObjectStore is configured — an unconfigured app
// just gets a 503 here, same shape any other optional feature degrades to.
// Deliberately not routed through CrudService: an attachment record isn't a metadata-driven entity
// (RecordID can't carry a typed FK to "whichever entity"), so permission is checked directly
// against the *target* entity's policies via CrudService.CheckRecordPermission — "can I edit this
// issue" is exactly "can I attach a file to it".
package attachmentroutes

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/web"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/attachments"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/permission"
)

// msgNoStorage answers every route that needs object storage when there is none.
const msgNoStorage = "Object storage is not configured."

func attachmentsTableFor(state *web.State, entity string) string {
	if t, ok := state.AttachmentTables[entity]; ok {
		return t
	}
	return "meta_attachments"
}

// ensureRecordPermission checks entity-level and record-level (ABAC) permission for action
// against recordID, writing the error response itself on failure.
func ensureRecordPermission(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	entity string,
	recordID uuid.UUID,
	action permission.EntityAction,
	rc *permission.RequestContext,
) bool {
	if err := state.Crud.CheckRecordPermission(
		r.Context(),
		entity,
		recordID,
		action,
		rc,
	); err != nil {
		web.Error(w, err)
		return false
	}
	return true
}

func attachmentToJSON(record *attachments.Record) map[string]any {
	var contentType any
	if record.ContentType != nil {
		contentType = *record.ContentType
	}
	return map[string]any{
		"id": record.ID, "entityName": record.EntityName, "recordId": record.RecordID,
		"filename": record.Filename, "key": record.Key, "size": record.Size,
		"contentType": contentType, "createdAt": record.CreatedAt,
	}
}

type upload struct {
	name, contentType string
	data              []byte
}

// readUpload reads the first file of a multipart body. The whole file is held in memory, so it is
// bounded; the body cap is a little over the file cap to leave room for the multipart framing.
func readUpload(w http.ResponseWriter, r *http.Request) (upload, error) {
	maxBytes := maxUploadBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+multipartOverheadBytes)
	invalid := func(err error) error {
		return action.NewError(http.StatusBadRequest, errcode.InvalidMultipart, err.Error())
	}

	mr, err := r.MultipartReader()
	if err != nil {
		return upload{}, invalid(err)
	}
	part, err := mr.NextPart()
	if errors.Is(err, io.EOF) {
		return upload{}, action.NewError(
			http.StatusBadRequest,
			"missing_file",
			"No file field found in the upload.",
		)
	}
	if err != nil {
		return upload{}, invalid(err)
	}
	file := upload{
		name:        cmp.Or(part.FileName(), "upload"),
		contentType: part.Header.Get(standard.HeaderContentType),
	}
	file.data, err = io.ReadAll(io.LimitReader(part, maxBytes+1))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || int64(len(file.data)) > maxBytes {
		return upload{}, action.NewError(
			http.StatusRequestEntityTooLarge,
			errcode.PayloadTooLarge,
			fmt.Sprintf("The file is larger than the %d byte limit.", maxBytes),
		)
	}
	if err != nil {
		return upload{}, invalid(err)
	}
	return file, nil
}

func uploadAttachment(w http.ResponseWriter, r *http.Request, state *web.State) {
	if state.ObjectStore == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusServiceUnavailable,
				"storage_not_configured",
				msgNoStorage,
			),
		)
		return
	}
	rc := web.RC(r)
	entity := r.PathValue("entity")
	recordID, err := uuid.Parse(r.PathValue("recordId"))
	if err != nil {
		web.Error(w, action.NotFound(""))
		return
	}
	if !ensureRecordPermission(w, r, state, entity, recordID, permission.ActionUpdate, rc) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}

	file, refused := readUpload(w, r)
	if refused != nil {
		web.Error(w, refused)
		return
	}
	filename, contentType, data := file.name, file.contentType, file.data

	key := fmt.Sprintf("%s/%s/%s/%s", entity, recordID, uuid.New(), filename)
	if err := state.ObjectStore.Put(r.Context(), tenantID, key, data, contentType); err != nil {
		web.Error(w, err)
		return
	}

	tx, err := state.Router.Begin(r.Context(), tenantID)
	if err != nil {
		state.ObjectStore.Delete(r.Context(), tenantID, key) //nolint:errcheck
		web.Error(w, err)
		return
	}
	table := attachmentsTableFor(state, entity)
	createdBy := web.ParseOptionalUUID(rc.UserID)
	var contentTypePtr *string
	if contentType != "" {
		contentTypePtr = &contentType
	}
	record, err := attachments.CreateAttachment(
		r.Context(),
		tx,
		table,
		attachments.NewAttachment{
			TenantID:    tenantID,
			Entity:      entity,
			RecordID:    recordID,
			Filename:    filename,
			Key:         key,
			Size:        int64(len(data)),
			ContentType: contentTypePtr,
			CreatedBy:   createdBy,
		},
	)
	if err != nil {
		tx.Rollback(r.Context())                             //nolint:errcheck
		state.ObjectStore.Delete(r.Context(), tenantID, key) //nolint:errcheck
		web.Error(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		state.ObjectStore.Delete(r.Context(), tenantID, key) //nolint:errcheck
		web.Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"data": attachmentToJSON(record)})
}

func listAttachments(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	entity := r.PathValue("entity")
	recordID, err := uuid.Parse(r.PathValue("recordId"))
	if err != nil {
		web.Error(w, action.NotFound(""))
		return
	}
	if !ensureRecordPermission(w, r, state, entity, recordID, permission.ActionRead, rc) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	tx, err := state.Router.Begin(r.Context(), tenantID)
	if err != nil {
		web.Error(w, err)
		return
	}
	table := attachmentsTableFor(state, entity)
	records, err := attachments.ListAttachments(r.Context(), tx, table, tenantID, entity, recordID)
	if err != nil {
		tx.Rollback(r.Context()) //nolint:errcheck
		web.Error(w, err)
		return
	}
	tx.Commit(r.Context()) //nolint:errcheck

	data := make([]map[string]any, len(records))
	for i, rec := range records {
		data[i] = attachmentToJSON(rec)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

// attachmentRef names an attachment of one record.
type attachmentRef struct {
	entity                     string
	record, attachment, tenant uuid.UUID
	table                      string
}

// loadOwnedAttachment looks up the attachment and checks it actually belongs to
// (entity, recordID) — the attachmentId path segment alone is already tenant-scoped, but
// cross-checking the parent keeps a mismatched URL a clean 404 rather than silently serving it.
// Writes the error response itself on failure.
func loadOwnedAttachment(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	ref attachmentRef,
) (*attachments.Record, bool) {
	entity, recordID, attachmentID, tenantID, table := ref.entity, ref.record, ref.attachment, ref.tenant, ref.table
	tx, err := state.Router.Begin(r.Context(), tenantID)
	if err != nil {
		web.Error(w, err)
		return nil, false
	}
	record, err := attachments.GetAttachment(r.Context(), tx, table, tenantID, attachmentID)
	if err != nil {
		tx.Rollback(r.Context()) //nolint:errcheck
		web.Error(w, err)
		return nil, false
	}
	tx.Commit(r.Context()) //nolint:errcheck
	if record == nil || record.EntityName != entity || record.RecordID != recordID {
		web.Error(w, action.NotFound(""))
		return nil, false
	}
	return record, true
}

func downloadAttachment(w http.ResponseWriter, r *http.Request, state *web.State) {
	if state.ObjectStore == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusServiceUnavailable,
				"storage_not_configured",
				msgNoStorage,
			),
		)
		return
	}
	rc := web.RC(r)
	entity := r.PathValue("entity")
	recordID, err := uuid.Parse(r.PathValue("recordId"))
	if err != nil {
		web.Error(w, action.NotFound(""))
		return
	}
	attachmentID, err := uuid.Parse(r.PathValue("attachmentId"))
	if err != nil {
		web.Error(w, action.NotFound(""))
		return
	}
	if !ensureRecordPermission(w, r, state, entity, recordID, permission.ActionRead, rc) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	table := attachmentsTableFor(state, entity)
	record, ok := loadOwnedAttachment(w, r, state, attachmentRef{
		entity:     entity,
		record:     recordID,
		attachment: attachmentID,
		tenant:     tenantID,
		table:      table,
	})
	if !ok {
		return
	}

	data, found, err := state.ObjectStore.Get(r.Context(), tenantID, record.Key)
	if err != nil {
		web.Error(w, err)
		return
	}
	if !found {
		web.Error(w, action.NotFound("The file is missing from object storage."))
		return
	}

	contentType := "application/octet-stream"
	if record.ContentType != nil {
		contentType = *record.ContentType
	}
	// Content-Disposition: attachment — never inline — so a browser downloads rather than
	// renders whatever contentType the uploader claimed (a caller-supplied, unverified value).
	w.Header().Set(standard.HeaderContentType, contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", record.Filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func deleteAttachment(w http.ResponseWriter, r *http.Request, state *web.State) {
	if state.ObjectStore == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusServiceUnavailable,
				"storage_not_configured",
				msgNoStorage,
			),
		)
		return
	}
	rc := web.RC(r)
	entity := r.PathValue("entity")
	recordID, err := uuid.Parse(r.PathValue("recordId"))
	if err != nil {
		web.Error(w, action.NotFound(""))
		return
	}
	attachmentID, err := uuid.Parse(r.PathValue("attachmentId"))
	if err != nil {
		web.Error(w, action.NotFound(""))
		return
	}
	if !ensureRecordPermission(w, r, state, entity, recordID, permission.ActionDelete, rc) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	table := attachmentsTableFor(state, entity)
	record, ok := loadOwnedAttachment(w, r, state, attachmentRef{
		entity:     entity,
		record:     recordID,
		attachment: attachmentID,
		tenant:     tenantID,
		table:      table,
	})
	if !ok {
		return
	}

	tx, err := state.Router.Begin(r.Context(), tenantID)
	if err != nil {
		web.Error(w, err)
		return
	}
	if err := attachments.DeleteAttachment(
		r.Context(),
		tx,
		table,
		tenantID,
		attachmentID,
	); err != nil {
		tx.Rollback(r.Context()) //nolint:errcheck
		web.Error(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		web.Error(w, err)
		return
	}

	// Best-effort — the metadata row (the thing permission/listing/download actually rely on)
	// is already gone at this point regardless of whether the blob cleanup itself succeeds; a
	// failed delete here leaves an orphaned object in storage, not a dangling metadata
	// reference, so it's logged rather than turned into a failed request.
	if err := state.ObjectStore.Delete(r.Context(), tenantID, record.Key); err != nil {
		slog.WarnContext(
			r.Context(),
			"failed to delete attachment blob from object storage",
			"key",
			record.Key,
			standard.LogError,
			err,
		)
	}
	w.WriteHeader(http.StatusNoContent)
}

// defaultMaxUploadBytes is the largest attachment accepted unless ATTACHMENT_MAX_BYTES says
// otherwise. Uploads are buffered in memory (then handed to the ObjectStore in one Put), so this
// bounds memory per in-flight upload.
const (
	defaultMaxUploadBytes  = 25 << 20
	multipartOverheadBytes = 1 << 20
)

func maxUploadBytes() int64 {
	if n := env.Int("ATTACHMENT_MAX_BYTES", defaultMaxUploadBytes); n > 0 {
		return int64(n)
	}
	return defaultMaxUploadBytes
}

func Mount(r *router.Router, state *web.State) {
	acc := web.AccessGroups(r, state)
	wrap := func(h func(http.ResponseWriter, *http.Request, *web.State)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h(w, r, state) }
	}
	state.HandleRecordPost("attachments", wrap(uploadAttachment))
	acc.Authenticated.Get("/api/{entity}/{recordId}/attachments", wrap(listAttachments))
	acc.Authenticated.Get(
		"/api/{entity}/{recordId}/attachments/{attachmentId}/download",
		wrap(downloadAttachment),
	)
	acc.Authenticated.Delete(
		"/api/{entity}/{recordId}/attachments/{attachmentId}",
		wrap(deleteAttachment),
	)
}
