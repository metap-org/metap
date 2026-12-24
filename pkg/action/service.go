package action

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy"
)

// CrudService is the only thing a transport layer calls for record operations. Orchestrates:
// permission check -> field-metadata-driven validation -> query planning -> DB write -> workflow
// status assignment -> outbox enqueue.
// Metadata is an *atomic.Pointer[metadata.MetadataRegistry]. Every method here loads a snapshot
// once, synchronously, near the top (via registryFor) and uses that same snapshot for the rest of
// the call.
type Service struct {
	router      TxBeginner
	metadata    *atomic.Pointer[metadata.MetadataRegistry]
	permissions PermissionChecker
	// access answers the entity-level question for the entity being read or written. It is the
	// same PermissionChecker unless the service came from Trusted. Reads of OTHER entities (related
	// display) always go to permissions: Trusted skips the question about the entity a job works
	// on, not what a record may show of the entities it points to.
	access EntityAccess

	// audit is the opt-in general-purpose audit trail — nil (via NewCrudService) preserves every
	// existing deployment's behavior exactly; WithAudit is the second, additive constructor a
	// binary opts into.
	auditStore audit.Store

	// contextInvalidation closes the gap where automatic AUTH_CONTEXT_ENTITY cache invalidation
	// used to live only inside a now-removed REST update handler — nil (the default) preserves
	// every existing deployment's behavior exactly.
	contextInvalidation *contextInvalidationConfig

	// metadataResolver is opt-in per-tenant metadata resolution — nil (the default) preserves
	// today's behavior exactly: every tenant shares the one Metadata snapshot above.
	metadataResolver metadata.MetadataResolver
}

type contextInvalidationConfig struct {
	// entityName is the entity AUTH_CONTEXT_ENTITY names; only writes to it invalidate.
	entityName string
	cache      ContextInvalidator
}

func NewService(
	router TxBeginner,
	md *atomic.Pointer[metadata.MetadataRegistry],
	permissions PermissionChecker,
) *Service {
	return &Service{
		router:      router,
		metadata:    md,
		permissions: permissions,
		access:      permissions,
	}
}

// WithAudit is the same as NewCrudService, plus an audit trail sink every create/update/
// delete/transition records to — but only for an entity whose own EntityAuditConfig.Enabled is
// true.
func WithAudit(
	router TxBeginner,
	md *atomic.Pointer[metadata.MetadataRegistry],
	permissions PermissionChecker,
	store audit.Store,
) *Service {
	return &Service{
		router:      router,
		metadata:    md,
		permissions: permissions,
		access:      permissions,
		auditStore:  store,
	}
}

// Trusted returns a copy of the service that does not ask the entity-level question: the caller is
// code (a job, a bootstrap, a sweep) acting on every entity of its own service, not a person whose
// roles bound what they may touch. Record-level policy, field rules, scopes and masking still apply
// to whoever the RequestContext names, so a trusted service run with a user's context still cannot
// show them a record or field their policies hide.
//
// The name is the point: a reader sees at the call site that the role check is off. Everything
// else reaches a CrudService through NewCrudService or WithAudit, which check.
func (s *Service) Trusted() *Service {
	c := *s
	c.access = trustedAccess{}
	return &c
}

// ContextInvalidator drops what is cached about a caller's context attributes (httpapi's
// ContextAttributesCache is the one implementation).
type ContextInvalidator interface {
	Invalidate(tenantID, userID uuid.UUID)
}

// WithContextInvalidation is the AUTH_CONTEXT_ENTITY cache invalidation: a write to a record of
// entityName drops the cached attributes of the users it describes. cache must be the instance
// authentication reads from. app.Run chains it on when AUTH_CONTEXT_ENTITY is set.
func (s *Service) WithContextInvalidation(entityName string, cache ContextInvalidator) *Service {
	s.contextInvalidation = &contextInvalidationConfig{
		entityName: entityName,
		cache:      cache,
	}
	return s
}

// WithMetadataResolver is the opt-in per-tenant metadata resolution. Every existing caller that
// never calls this keeps resolving against the plain atomic.Pointer snapshot, unchanged.
func (s *Service) WithMetadataResolver(resolver metadata.MetadataResolver) *Service {
	s.metadataResolver = resolver
	return s
}

// registryFor is the one place every method below resolves "the registry this call should see".
// nil resolver (the default) falls back to the plain atomic.Pointer snapshot — today's
// single-global-registry behavior exactly.
func (s *Service) registryFor(
	ctx context.Context,
	tenantID uuid.UUID,
) (*metadata.MetadataRegistry, error) {
	if s.metadataResolver != nil {
		return s.metadataResolver.Resolve(ctx, tenantID)
	}
	return s.metadata.Load(), nil
}

// auditEntryFor completes one audit-trail entry for the write that is about to commit, or reports
// false when there is nothing to record: no audit store is configured on this service, or the
// entity does not opt in (entity.Audit). data is the record as written (read back from the row), the
// source of the entry's parent when the entity declares EntityAuditConfig.Parent.
//
// The entry is written to the outbox in the write's own transaction (audit.Enqueue), so it exists
// exactly when the write does; the audit drain moves it into the tenant's chain afterwards.
func (s *Service) auditEntryFor(
	entity metadata.EntityDefinition,
	data Object,
	entry audit.Entry,
) (audit.Entry, bool) {
	if s.auditStore == nil {
		return entry, false
	}
	config := entity.Audit
	if config == nil || !config.Enabled {
		return entry, false
	}
	// Write-side redaction, applied here rather than at each of the 4 call sites precisely
	// because this is the one choke point all of them pass through.
	audit.RedactDiffFields(entry.Diff, config.RedactedFields)
	if parentEntity := entity.AuditParentEntity(); parentEntity != "" {
		if id, ok := parentIDOf(data, config.Parent); ok {
			entry.ParentEntity, entry.ParentID = &parentEntity, &id
		}
	}
	return entry, true
}

// parentIDOf reads the parent reference field's value (a uuid string) from a record's data; false
// when it is absent, null or not a uuid (a record with no parent, e.g. a tenant-wide rule).
func parentIDOf(data Object, field string) (uuid.UUID, bool) {
	raw, ok := data[field]
	if !ok {
		return uuid.Nil, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil || s == "" {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

// contextMembers are the users whose context attributes a write to entityName may have changed: the
// userId of each of the records given (before and after, so a record that moved to someone else
// forgets both). None unless context invalidation is configured for entityName. The data must be
// the record as stored, not what the actor may read back.
func (s *Service) contextMembers(entityName string, records ...Object) []uuid.UUID {
	if s.contextInvalidation == nil || s.contextInvalidation.entityName != entityName {
		return nil
	}
	var out []uuid.UUID
	for _, data := range records {
		var raw string
		if v, ok := data["userId"]; !ok || json.Unmarshal(v, &raw) != nil {
			continue
		}
		if id, err := uuid.Parse(raw); err == nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// forgetContext drops the cached context attributes of members once the write in ctx is committed:
// now, or when the unit of work around it commits.
func (s *Service) forgetContext(ctx context.Context, tenantID uuid.UUID, members []uuid.UUID) {
	if len(members) == 0 {
		return
	}
	cache := s.contextInvalidation.cache
	tenancy.OnCommit(ctx, func() {
		for _, member := range members {
			cache.Invalidate(tenantID, member)
		}
	})
}

// enrichRecordForActions resolves cross-record permission conditions (a record-level policy's
// condition referencing a related record via a dotted attribute path, resolved one hop through a
// Reference field). Builds a *copy* of record with each such relation field's value replaced by
// the related record's own data — never mutates the caller's copy. Only runs when
// snapshot.RequiredRelationFields(action) (for the union of actions) is non-empty.
func (s *Service) enrichRecordForActions(
	ctx context.Context,
	entity metadata.EntityDefinition,
	snapshot *permission.PermissionSnapshot,
	actions []permission.EntityAction,
	tenantID uuid.UUID,
	registry *metadata.MetadataRegistry,
	record Object,
) (Object, error) {
	relationFields := requiredRelations(snapshot, actions)
	if len(relationFields) == 0 {
		return record, nil
	}

	enriched := maps.Clone(record)
	if enriched == nil {
		enriched = Object{}
	}

	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	for _, name := range relationFields {
		field := findField(entity, name)
		if field == nil || field.Kind != metadata.KindReference || field.RefEntity == nil {
			continue
		}
		refID, ok := referencedID(record, name)
		if !ok {
			continue
		}
		refEntityDef, ok := registry.GetEntity(*field.RefEntity)
		if !ok {
			continue
		}
		relatedData, err := fetchRelatedData(ctx, tx, refID, tenantID, refEntityDef)
		if err != nil {
			return nil, err
		}
		if relatedData != nil {
			b, _ := json.Marshal(relatedData)
			enriched[name] = b
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return enriched, nil
}

// requiredRelations is the reference fields the record policies of these actions read through.
func requiredRelations(
	snapshot *permission.PermissionSnapshot,
	actions []permission.EntityAction,
) []string {
	var out []string
	seen := map[string]bool{}
	for _, action := range actions {
		for _, field := range snapshot.RequiredRelationFields(action) {
			if !seen[field] {
				seen[field] = true
				out = append(out, field)
			}
		}
	}
	return out
}

// referencedID is the record id a reference field of data holds, if it holds one.
func referencedID(data Object, field string) (uuid.UUID, bool) {
	var s string
	if json.Unmarshal(data[field], &s) != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

func findField(entity metadata.EntityDefinition, name string) *metadata.EntityField {
	for i := range entity.Fields {
		if entity.Fields[i].Name == name {
			return &entity.Fields[i]
		}
	}
	return nil
}

// displayReferenceFields are the Reference fields of entity a list view displays (they name a
// RefDisplayField).
func displayReferenceFields(entity metadata.EntityDefinition) []metadata.EntityField {
	var out []metadata.EntityField
	for _, f := range entity.Fields {
		if f.Kind == metadata.KindReference && f.RefDisplayField != nil {
			out = append(out, f)
		}
	}
	return out
}

// relatedAccess holds, for each related entity a list displays, the permission snapshot of the
// ones the caller may read at all (an entity the caller cannot read is absent).
type relatedAccess map[string]*permission.PermissionSnapshot

// loadRelatedAccess reads the related entities' permissions. It runs before the list opens its
// transaction: a snapshot is a database read of its own, and asking for one while a transaction
// holds a connection takes a second connection per request, which with enough concurrent lists
// leaves every pooled connection waiting for another.
func (s *Service) loadRelatedAccess(
	ctx context.Context,
	entity metadata.EntityDefinition,
	rc *permission.RequestContext,
	tenantID uuid.UUID,
) (relatedAccess, error) {
	out := relatedAccess{}
	for _, f := range displayReferenceFields(entity) {
		ref := *f.RefEntity
		if _, done := out[ref]; done {
			continue
		}
		decision, err := s.permissions.CanReadEntity(ctx, rc, ref)
		if err != nil {
			return nil, err
		}
		if !decision.Allowed {
			continue
		}
		snapshot, err := permission.SnapshotFor(ctx, s.permissions, rc, tenantID, ref)
		if err != nil {
			return nil, err
		}
		out[ref] = snapshot
	}
	return out, nil
}

// hydrateRelatedDisplay is the "Mode 2" batch display hydration — the list-only counterpart to
// enrichRecordForActions, but for a different purpose: that method resolves relations
// *permission conditions* need, invisibly; this resolves relations a *list view* wants to
// display (any Reference field that declares RefDisplayField), and its result —
// RecordDto.RelatedDisplay — is exactly what gets returned to the caller. One batched
// WHERE id = ANY($1) query per such field for the whole page, not per row.
//
// Runs after field-level read masking so a field the caller isn't allowed to see at all can't get
// a display value either, skips a field entirely if the caller can't read its target entity at
// all, and evaluates each related record's own record-level read policy before including its
// display value: a display convenience must not leak a value the caller would get a 403 for
// reading directly.
func (s *Service) hydrateRelatedDisplay(
	ctx context.Context,
	entity metadata.EntityDefinition,
	read relatedRead,
	records []Record,
) ([]Record, error) {
	displayFields := displayReferenceFields(entity)
	if len(displayFields) == 0 {
		return records, nil
	}

	resolved := map[string]map[uuid.UUID]string{} // field name -> (related record id -> display value)
	for _, field := range displayFields {
		values, err := read.displayValues(ctx, field, records)
		if err != nil {
			return nil, err
		}
		if values != nil {
			resolved[field.Name] = values
		}
	}
	if len(resolved) == 0 {
		return records, nil
	}

	out := make([]Record, len(records))
	for i, record := range records {
		if display := displayOf(record, displayFields, resolved); len(display) > 0 {
			record.RelatedDisplay = display
		}
		out[i] = record
	}
	return out, nil
}

// displayOf is the display value of each reference the record holds that could be resolved.
func displayOf(
	record Record,
	fields []metadata.EntityField,
	resolved map[string]map[uuid.UUID]string,
) map[string]string {
	display := map[string]string{}
	for _, field := range fields {
		id, ok := referencedID(record.Data, field.Name)
		if !ok {
			continue
		}
		if v, ok := resolved[field.Name][id]; ok {
			display[field.Name] = v
		}
	}
	return display
}

// relatedRead is what reading related records for one caller takes. access holds the permissions of
// the related entities, loaded before tx began.
type relatedRead struct {
	rc       *permission.RequestContext
	tenantID uuid.UUID
	registry *metadata.MetadataRegistry
	tx       pgx.Tx
	access   relatedAccess
}

// displayValues is, for one reference field, the display value of every referenced record the
// caller may read. nil means there is nothing to show for this field.
func (r relatedRead) displayValues(
	ctx context.Context,
	field metadata.EntityField,
	records []Record,
) (map[uuid.UUID]string, error) {
	refEntity := *field.RefEntity
	snapshot, ok := r.access[refEntity]
	if !ok {
		return nil, nil // the caller cannot read the related entity at all
	}
	idSet := map[uuid.UUID]bool{}
	for _, record := range records {
		if id, ok := referencedID(record.Data, field.Name); ok {
			idSet[id] = true
		}
	}
	if len(idSet) == 0 {
		return nil, nil
	}
	refEntityDef, ok := r.registry.GetEntity(refEntity)
	if !ok {
		return nil, nil
	}
	ids := slices.Collect(maps.Keys(idSet))
	related, err := fetchRelatedRecordsBatch(ctx, r.tx, ids, r.tenantID, refEntityDef)
	if err != nil || len(related) == 0 {
		return nil, err
	}

	values := map[uuid.UUID]string{}
	for id, data := range related {
		decision := snapshot.CanAccessRecord(
			r.rc,
			refEntity,
			refEntityDef.Scopes,
			id.String(),
			permission.JsonObject(data),
			permission.ActionRead,
			"",
		)
		raw, ok := data[*field.RefDisplayField]
		if !decision.Allowed || !ok {
			continue
		}
		var v string
		if json.Unmarshal(raw, &v) == nil {
			values[id] = v
		}
	}
	return values, nil
}
