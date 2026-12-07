package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/metadata"
)

// rejectSystemFields returns a field error for every System field present in a user payload.
// System fields are written only by SetSystemFields.
func rejectSystemFields(entity metadata.EntityDefinition, data Object) FieldErrors {
	var errs FieldErrors
	for _, name := range metadata.SystemFieldNames(entity) {
		if _, present := data[name]; present {
			if errs == nil {
				errs = FieldErrors{}
			}
			errs[name] = append(errs[name], "system_field")
		}
	}
	return errs
}

// SetSystemFields writes System fields of one record (e.g. an API key's lastUsedAt) for a
// platform-internal caller. Unlike Update it takes no RequestContext and checks no permission —
// it must never be reachable from a request payload — and it deliberately does **not** bump
// version (a user editing the record must not get a version_conflict because the platform
// touched a counter), does not change updated_at/updated_by, emits no outbox event and writes no
// audit entry. Every key must be a declared System field of the entity and pass that field's
// kind validation. Returns found=false when no live record matches.
func (s *Service) SetSystemFields(
	ctx context.Context,
	tenantID uuid.UUID,
	entityName string,
	id uuid.UUID,
	fields Object,
) (found bool, err error) {
	registry, err := s.registryFor(ctx, tenantID)
	if err != nil {
		return false, err
	}
	entity, ok := registry.GetEntity(entityName)
	if !ok {
		return false, fmt.Errorf("entity %q not found", entityName)
	}
	declared, patch, err := systemPatch(entity, fields)
	if err != nil {
		return false, err
	}
	sets := make([]string, len(declared))
	for i, f := range declared {
		sets[i] = quoteCol(f.Name) + " = r." + quoteCol(f.Name)
	}

	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// When this is the context entity, who the record describes before and after the write.
	var before, after *string
	watched := s.contextInvalidation != nil && s.contextInvalidation.entityName == entityName
	userOf := func(into **string) error {
		if !watched {
			return nil
		}
		err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT to_jsonb(t) ->> 'userId' FROM %s t WHERE t.id = $1`, entity.TableName), id).
			Scan(into)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := userOf(&before); err != nil {
		return false, err
	}
	tag, err := tx.Exec(
		ctx,
		fmt.Sprintf(
			`UPDATE %s AS t SET %s FROM jsonb_to_record($1::jsonb) AS r(%s) WHERE t.id = $2 AND t.deleted = false`,
			entity.TableName,
			strings.Join(sets, ", "),
			recordTypeList(declared),
		),
		patch,
		id,
	)
	if err != nil {
		return false, err
	}
	if err := userOf(&after); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	s.forgetContext(ctx, tenantID, s.contextMembers(entityName, userRecords(before, after)...))
	return tag.RowsAffected() == 1, nil
}

// systemPatch checks that every key is a system field with a valid value, and returns those fields
// with the values as one JSON object.
func systemPatch(
	entity metadata.EntityDefinition,
	fields Object,
) ([]metadata.EntityField, json.RawMessage, error) {
	system := map[string]bool{}
	for _, name := range metadata.SystemFieldNames(entity) {
		system[name] = true
	}
	var declared []metadata.EntityField
	for _, f := range entity.Fields {
		if _, present := fields[f.Name]; present {
			declared = append(declared, f)
		}
	}
	for name := range fields {
		if !system[name] {
			return nil, nil, fmt.Errorf("field %q of %q is not a system field", name, entity.Name)
		}
	}
	validated, fieldErrors := ValidatePayload(metadata.EntityDefinition{
		Name:   entity.Name,
		Fields: declared,
	}, fields)
	if fieldErrors != nil {
		return nil, nil, fmt.Errorf(
			"invalid system field values for %q: %v",
			entity.Name,
			fieldErrors,
		)
	}
	patch, err := json.Marshal(validated)
	return declared, patch, err
}

func userRecords(users ...*string) []Object {
	var out []Object
	for _, user := range users {
		if user != nil {
			raw, _ := json.Marshal(*user)
			out = append(out, Object{"userId": raw})
		}
	}
	return out

}
