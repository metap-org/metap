// Shared helpers used across crud's per-operation files — error-response mapping, row<->DTO
// conversion, field/record masking, capability computation, and the delete-time
// reference-integrity guard.
package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/workflow"
)

// recordColumns: every entity is a dedicated table-per-entity table — one table already means
// one entity, so there is no "entity" discriminator column to select.
// (record reads and writes are built per entity in record_sql.go)

// recomputeFields fills in every Computed field's value from the rest of data — called from
// create/update after ValidatePayload has already accepted the payload, before the write lands.
// Always overwrites whatever the client sent for a computed field, if anything.
func recomputeFields(entity metadata.EntityDefinition, data Object) {
	for _, field := range entity.Fields {
		if field.Computed == nil {
			continue
		}
		rendered := metadata.RenderExpression(
			field.Computed.Expression,
			func(name string) (string, bool) {
				raw, ok := data[name]
				if !ok {
					return "", false
				}
				return computedTokenToString(raw), true
			},
		)
		b, _ := json.Marshal(rendered)
		data[field.Name] = b
	}
}

// computedTokenToString: String values pass through as-is, null/absent renders empty, everything
// else uses Go's default JSON-to-string rendering (acceptable for v1's "string template").
func computedTokenToString(raw json.RawMessage) string {
	if isJSONNull(raw) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		switch vv := v.(type) {
		case float64:
			return formatFloat(vv)
		case bool:
			if vv {
				return "true"
			}
			return "false"
		default:
			b, _ := json.Marshal(v)
			return string(b)
		}
	}
	return string(raw)
}

func formatFloat(f float64) string {
	if f == float64(int64(f)) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%g", f)
}

func parseUserID(rc *permission.RequestContext) (*uuid.UUID, error) {
	if rc.UserID == "" {
		return nil, nil
	}
	id, err := uuid.Parse(rc.UserID)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func forbidden(decision permission.PermissionDecision) *Error {
	reason := decision.Reason
	if reason == "" {
		reason = errcode.Forbidden
	}
	return NewError(http.StatusForbidden, reason, "")
}

func forbiddenWithField(decision permission.PermissionDecision) *Error {
	reason := decision.Reason
	if reason == "" {
		reason = errcode.Forbidden
	}
	if decision.Field != "" {
		return NewError(
			http.StatusForbidden,
			reason,
			"",
		).WithFields(map[string][]string{decision.Field: {errcode.Forbidden}})
	}
	return NewError(http.StatusForbidden, reason, "")
}

// compositeUniqueIndexName reproduces the reconciler's composite unique index naming exactly for
// any name that didn't need its 63-byte truncate-with-hash fallback — duplicated here rather than depended on, same "duplicate the trivial pure naming
// logic" convention metap-peripherals's own index naming already uses.
func compositeUniqueIndexName(prefix string, fields []string) string {
	return prefix + strings.Join(fields, "_")
}

// uniqueViolation maps a Postgres unique-index violation (caught after the fact at the
// INSERT/UPDATE call site) to a 409 naming *what* collided. Returns (zero, false) for any other
// error, so the caller's generic error fallback still applies.
func uniqueViolation(entity metadata.EntityDefinition, err error) (*Error, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return nil, false
	}
	constraintName := pgErr.ConstraintName
	if constraintName == "" {
		return unnamedUniqueViolation(entity), true
	}

	mangled := strings.ReplaceAll(entity.Name, ".", "_")
	prefix := "uniq_" + mangled + "_"

	for _, constraint := range entity.UniqueConstraints {
		if compositeUniqueIndexName(prefix, constraint.Fields) == constraintName {
			fieldErrors := map[string][]string{}
			for _, f := range constraint.Fields {
				fieldErrors[f] = []string{
					"A record with this combination of values already exists.",
				}
			}
			return NewError(
					http.StatusConflict,
					errcode.UniqueViolation,
					"",
				).WithFields(fieldErrors),
				true
		}
	}

	if field, ok := strings.CutPrefix(constraintName, prefix); ok {
		return NewError(
				http.StatusConflict,
				errcode.UniqueViolation,
				"",
			).WithFields(map[string][]string{
				field: {"A record with this value already exists."},
			}),
			true
	}
	return unnamedUniqueViolation(entity), true
}

// foreignKeyViolation maps a reference the database refused at the INSERT/UPDATE call site: to a 400
// on the field when the record names nothing (or, for a SameScope reference, something in another
// scope), to a 409 when other records refer to this one by what the update would change.
func foreignKeyViolation(entity metadata.EntityDefinition, err error) (*Error, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		return nil, false
	}
	prefix := "fk_" + strings.ReplaceAll(entity.Name, ".", "_") + "_"
	for _, field := range entity.Fields {
		name := prefix + field.Name
		// Postgres cuts a longer identifier.
		if name[:min(len(name), 63)] != pgErr.ConstraintName {
			continue
		}
		message := "No such record."
		if field.RefScope != nil {
			message = fmt.Sprintf("No such record in this %s.", *field.RefScope)
		}
		return BadRequest("").WithFields(map[string][]string{field.Name: {message}}), true
	}
	return Conflict(errcode.RecordReferenced, "Other records refer to this one."), true
}

func unnamedUniqueViolation(entity metadata.EntityDefinition) *Error {
	return Conflict(
		errcode.UniqueViolation,
		fmt.Sprintf("A unique constraint was violated on %q.", entity.Name),
	)
}

// RouterUnavailable maps a tenancy.RouterError (an expected part of the tenant lifecycle) to a
// clean 4xx/5xx. Returns (zero, false) for any other error, so the caller's generic error
// fallback still applies.
func RouterUnavailable(err error) (*Error, bool) {
	var routerErr *tenancy.RouterError
	if !errors.As(err, &routerErr) {
		return nil, false
	}
	switch routerErr.Kind {
	case tenancy.ErrTenantSuspended, tenancy.ErrTenantExpired:
		return NewError(http.StatusForbidden, errcode.TenantUnavailable, ""), true
	case tenancy.ErrTenantMigrating, tenancy.ErrTenantProvisioning:
		return NewError(http.StatusServiceUnavailable, errcode.TenantUnavailable, ""), true
	case tenancy.ErrTenantDeleted:
		return NewError(http.StatusNotFound, errcode.TenantNotFound, ""), true
	case tenancy.ErrTenantElsewhere:
		return NewError(http.StatusMisdirectedRequest, errcode.TenantElsewhere, ""), true
	default: // ErrInvalidSchemaName: should never occur from real data — fall through as a real error
		return nil, false
	}
}

// referencingField is one (entity, field) pair delete() needs to check for an orphan reference.
type referencingField struct {
	refEntity     string
	refField      string
	refTable      string
	hasRealColumn bool
}

// referencingFields: every (entity, field) pair across the whole registry where field is a
// Reference kind pointing at targetEntity. Includes self-references.
func referencingFields(
	registry *metadata.MetadataRegistry,
	targetEntity string,
) []referencingField {
	var result []referencingField
	summaries := registry.ListEntities()
	sort.Slice(summaries, func(i, j int) bool { return summaries[i].Name < summaries[j].Name })
	for _, summary := range summaries {
		for _, field := range summary.Fields {
			if field.Kind == metadata.KindReference && field.RefEntity != nil &&
				*field.RefEntity == targetEntity {
				entityDef, _ := registry.GetEntity(summary.Name)
				result = append(result, referencingField{
					refEntity:     summary.Name,
					refField:      field.Name,
					refTable:      entityDef.TableName,
					hasRealColumn: metadata.FieldHasRealColumn(field),
				})
			}
		}
	}
	return result
}

// referencingRecordHit is one blocking row delete()'s reference-integrity guard found.
type referencingRecordHit struct {
	entity string
	field  string
	id     uuid.UUID
}

// maxReferencingHits bounds the total blocking rows reported across every referencing table
// combined.
const maxReferencingHits = 50

// findReferencingRecords runs one combined query per distinct physical table among refs. Returns
// every blocking row (up to maxReferencingHits total), not just the first.
func findReferencingRecords(
	ctx context.Context,
	tx pgx.Tx,
	tenantID, id uuid.UUID,
	refs []referencingField,
) ([]referencingRecordHit, error) {
	var hits []referencingRecordHit
	if len(refs) == 0 {
		return hits, nil
	}

	byTable := map[string][]referencingField{}
	for _, r := range refs {
		byTable[r.refTable] = append(byTable[r.refTable], r)
	}

	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		remaining := maxReferencingHits - int64(len(hits))
		if remaining <= 0 {
			break
		}
		found, err := referencingIn(ctx, tx, id, table, byTable[table], remaining)
		if err != nil {
			return nil, err
		}
		hits = append(hits, found...)
	}
	return hits, nil
}

// referencingIn finds rows of one table pointing at id through any of the fields.
func referencingIn(
	ctx context.Context,
	tx pgx.Tx,
	id uuid.UUID,
	table string,
	fields []referencingField,
	limit int64,
) ([]referencingRecordHit, error) {
	var clauses []string
	args := []any{id}
	for _, r := range fields {
		clauses = append(clauses, fmt.Sprintf(`"%s" = $%d::uuid`, r.refField, len(args)+1))
		args = append(args, id)
	}
	sql := fmt.Sprintf(
		"SELECT id FROM %s WHERE deleted = false AND id != $1 AND (%s) LIMIT %d",
		table, strings.Join(clauses, " OR "), limit,
	)
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	hits := make([]referencingRecordHit, len(ids))
	for i, rowID := range ids {
		hits[i] = referencingRecordHit{
			entity: fields[0].refEntity,
			field:  fields[0].refField,
			id:     rowID,
		}
	}
	return hits, nil
}

func scanRecordRow(scanner interface{ Scan(...any) error }, entityName string) (Record, error) {
	var dto Record
	var dataRaw json.RawMessage
	if err := scanner.Scan(
		&dto.ID,
		&dto.Code,
		&dto.Status,
		&dataRaw,
		&dto.Version,
		&dto.CreatedAt,
		&dto.UpdatedAt,
		&dto.CreatedBy,
		&dto.UpdatedBy,
	); err != nil {
		return Record{}, err
	}
	dto.Entity = entityName
	var data Object
	if err := json.Unmarshal(dataRaw, &data); err != nil {
		return Record{}, fmt.Errorf("%s's data was not a JSON object: %w", entityName, err)
	}
	dto.Data = data
	return dto, nil
}

func fetchExisting(
	ctx context.Context,
	tx pgx.Tx,
	id, tenantID uuid.UUID,
	entity metadata.EntityDefinition,
) (*Record, error) {
	row := tx.QueryRow(ctx, fmt.Sprintf(
		"SELECT %s FROM %s t WHERE t.id = $1 AND t.deleted = false",
		recordSelectList(entity),
		entity.TableName,
	), id)
	dto, err := scanRecordRow(row, entity.Name)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &dto, nil
}

// fetchExistingBatch is the batched counterpart to fetchExisting, for get_many — one query for
// every id instead of one fetchExisting call per id. Order is whatever = ANY($1) returns.
func fetchExistingBatch(
	ctx context.Context,
	tx pgx.Tx,
	ids []uuid.UUID,
	tenantID uuid.UUID,
	entity metadata.EntityDefinition,
) ([]Record, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(
		"SELECT %s FROM %s t WHERE t.id = ANY($1) AND t.deleted = false",
		recordSelectList(entity),
		entity.TableName,
	), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		dto, err := scanRecordRow(rows, entity.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

// fetchRelatedData is a raw data fetch for one hop of cross-record permission enrichment —
// deliberately no permission check on the related record: this never leaves the server as a
// response, it's only ever fed into PolicyCondition evaluation for the *current* record.
func fetchRelatedData(
	ctx context.Context,
	tx pgx.Tx,
	id, tenantID uuid.UUID,
	refEntity metadata.EntityDefinition,
) (Object, error) {
	row := tx.QueryRow(ctx, fmt.Sprintf(
		"SELECT %s FROM %s t WHERE t.id = $1 AND t.deleted = false",
		recordDataExpr(refEntity),
		refEntity.TableName,
	), id)
	var dataRaw json.RawMessage
	if err := row.Scan(&dataRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var data Object
	if err := json.Unmarshal(dataRaw, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// fetchRelatedRecordsBatch is the batched counterpart to fetchRelatedData, for
// hydrateRelatedDisplay — one query for every id a whole list page needs from a given related
// entity, instead of one query per row. Returns each related record's *whole* data.
func fetchRelatedRecordsBatch(
	ctx context.Context,
	tx pgx.Tx,
	ids []uuid.UUID,
	tenantID uuid.UUID,
	refEntity metadata.EntityDefinition,
) (map[uuid.UUID]Object, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(
		"SELECT t.id, %s FROM %s t WHERE t.id = ANY($1) AND t.deleted = false",
		recordDataExpr(refEntity),
		refEntity.TableName,
	), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[uuid.UUID]Object{}
	for rows.Next() {
		var id uuid.UUID
		var dataRaw json.RawMessage
		if err := rows.Scan(&id, &dataRaw); err != nil {
			return nil, err
		}
		var data Object
		if err := json.Unmarshal(dataRaw, &data); err == nil {
			result[id] = data
		}
	}
	return result, rows.Err()
}

// maskRecordForRead: the dedicated table's code/status columns mirror data.code/
// data[entity.Workflow.StateField] purely for indexing — FilterReadableFields only masks the
// data blob, so this masks the mirrored top-level columns the same way or a denied field's value
// still leaks through them.
func maskRecordForRead(
	entity metadata.EntityDefinition,
	rc *permission.RequestContext,
	snapshot *permission.PermissionSnapshot,
	row Record,
) Record {
	filteredData := snapshot.FilterReadableFields(rc, permission.JsonObject(row.Data))
	row.Data = filteredData
	if _, ok := filteredData["code"]; !ok {
		row.Code = nil
	}
	if entity.Workflow != nil {
		if _, ok := filteredData[entity.Workflow.StateField]; !ok {
			row.Status = nil
		}
	}
	return row
}

// computeCapabilities: what this caller may do with this record, so a UI can show each user only
// the actions (and workflow transitions) they can actually take. Every flag is the conjunction of
// the same checks the write path makes — entity-level policy, record-level policy, and for a
// transition the per-action policy and the guard — so a capability is never offered and then
// refused. actors is `$workflow.actors` for this record (nil when no guard reads it).
func computeCapabilities(
	entity metadata.EntityDefinition,
	rc *permission.RequestContext,
	snapshot *permission.PermissionSnapshot,
	id uuid.UUID,
	existingData Object,
	actors map[string]string,
) RecordCapabilities {
	allFieldNames := make([]string, len(entity.Fields))
	for i, f := range entity.Fields {
		allFieldNames[i] = f.Name
	}
	writableFields := snapshot.WritableFields(
		rc,
		allFieldNames,
		permission.JsonObject(existingData),
		true,
	)

	decide := func(action permission.EntityAction) permission.PermissionDecision {
		return snapshot.CanAccessRecord(
			rc,
			entity.Name,
			entity.Scopes,
			id.String(),
			permission.JsonObject(existingData),
			action,
			"",
		)
	}
	may := func(action permission.EntityAction) bool {
		return decide(action).Allowed &&
			snapshot.CanPerformEntityAction(rc, entity.Name, action).Allowed
	}
	canUpdate := may(permission.ActionUpdate)
	canDelete := may(permission.ActionDelete)
	transitions := transitionsFrom(
		entity,
		rc,
		snapshot,
		existingData,
		actors,
		decide(permission.ActionTransition),
	)

	return RecordCapabilities{
		WritableFields: writableFields,
		CanUpdate:      canUpdate,
		CanDelete:      canDelete,
		Transitions:    transitions,
	}
}

// transitionsFrom lists the workflow transitions leaving the record's state, each with why the
// caller cannot take it, if they cannot.
func transitionsFrom(
	entity metadata.EntityDefinition,
	rc *permission.RequestContext,
	snapshot *permission.PermissionSnapshot,
	data Object,
	actors map[string]string,
	record permission.PermissionDecision,
) []TransitionAvailability {
	if entity.Workflow == nil {
		return nil
	}
	var current string
	if raw, ok := data[entity.Workflow.StateField]; ok {
		_ = json.Unmarshal(raw, &current)
	}
	if current == "" {
		return nil
	}
	guardSubject := workflow.WithWorkflowContext(data, actors)
	var out []TransitionAvailability
	for _, transition := range entity.Workflow.Transitions {
		if transition.From != current {
			continue
		}
		if !record.Allowed {
			var reason *string
			if record.Reason != "" {
				reason = &record.Reason
			}
			out = append(out, TransitionAvailability{
				Action:    transition.Action,
				Available: false,
				Reason:    reason,
			})
			continue
		}
		if decision := snapshot.CanTransitionAction(
			rc,
			entity.Name,
			transition.Action,
		); !decision.Allowed {
			out = append(out, TransitionAvailability{
				Action:    transition.Action,
				Available: false,
				Reason:    &decision.Reason,
			})
			continue
		}
		out = append(out, guarded(entity, transition, guardSubject, rc))
	}
	return out
}

// guarded is the availability the transition's own guard allows.
func guarded(
	entity metadata.EntityDefinition,
	transition metadata.WorkflowTransition,
	subject Object,
	rc *permission.RequestContext,
) TransitionAvailability {
	out := TransitionAvailability{
		Action:    transition.Action,
		Available: true,
	}
	err := workflow.RunGuard(&transition, subject, rc)
	if err == nil {
		return out
	}
	reason, details := workflow.Explain(err, &entity)
	out.Available = false
	out.Reason = &reason
	if key, ok := details["messageKey"].(string); ok && key != "" {
		out.ReasonKey = &key
	}
	return out

}

// sortFieldValue: nil when the field is genuinely unset (missing key or explicit JSON null) —
// distinct from a real empty string.
func sortFieldValue(row Record, field string) *string {
	switch field {
	case "createdAt":
		s := row.CreatedAt.Format(standard.TimestampNanos)
		return &s
	case "updatedAt":
		s := row.UpdatedAt.Format(standard.TimestampNanos)
		return &s
	}
	raw, ok := row.Data[field]
	if !ok || isJSONNull(raw) {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return &s
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		s := formatFloat(f)
		return &s
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		if b {
			s := "true"
			return &s
		}
		s := "false"
		return &s
	}
	s = string(raw)
	return &s
}
