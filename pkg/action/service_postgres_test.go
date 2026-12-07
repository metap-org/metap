//go:build integration

// E2E tests running the full CrudService lifecycle against a real Postgres.
package action

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metap-org/metap/pkg/permission/policypg"
	"github.com/metap-org/metap/pkg/secrets"

	"github.com/metap-org/metap/pkg/testkit"
	"github.com/stretchr/testify/require"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
	"github.com/metap-org/metap/pkg/reconciler"
	"github.com/metap-org/metap/pkg/tenancy"
)

const (
	ordersTable        = "entities.test_orders"
	auditedOrdersTable = "entities.test_audited_orders"
	parentsTable       = "entities.test_parents"
	childrenTable      = "entities.test_children"
	peopleTable        = "entities.test_people"
	apiKeysTable       = "entities.test_api_keys"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testkit.NewPostgres(t)
	ensureCoreTestTables(t, pool)
	return pool
}

func ensureCoreTestTables(t *testing.T, pool *pgxpool.Pool) {
	ctx := context.Background()
	must := func(err error) {
		require.NoError(t, err)
	}
	_, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS entities")
	must(err)
}

// reconcileEntities creates (or converges) each entity's table the way production does, through
// the reconciler, so a test never hand-rolls a table shape that could drift from what Compile builds.
// Referenced entities may come after the ones that reference them, so it retries until no progress.
func reconcileEntities(pool *pgxpool.Pool, entities ...metadata.EntityDefinition) {
	pending := entities
	for len(pending) > 0 {
		var failed []metadata.EntityDefinition
		var lastErr error
		for _, e := range pending {
			if _, err := reconciler.ReconcileWithScope(
				context.Background(),
				pool,
				uuid.Nil,
				e,
				nil,
				reconciler.ScopeAllTenants,
			); err != nil {
				failed = append(failed, e)
				lastErr = err
			}
		}
		if len(failed) == len(pending) {
			panic(lastErr)
		}
		pending = failed
	}
}

func cleanupTenant(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID) {
	ctx := context.Background()
	for _, table := range []string{ordersTable, auditedOrdersTable, parentsTable, childrenTable, peopleTable, apiKeysTable} {
		pool.Exec(
			ctx,
			`DELETE FROM meta_outbox_events WHERE aggregate_id IN (SELECT id FROM `+table+`)`,
		)
	}
	pool.Exec(ctx, `DELETE FROM meta_workflow_events`)
	pool.Exec(ctx, `DELETE FROM meta_audit_trail_entries`)
	for _, table := range []string{ordersTable, auditedOrdersTable, parentsTable, childrenTable, peopleTable, apiKeysTable} {
		pool.Exec(ctx, `DELETE FROM `+table+``)
	}
	pool.Exec(ctx, `DELETE FROM meta_policies`)
}

// testRouter: no meta_tenants row is ever inserted by these tests, so Router.Begin always
// takes the unregistered-tenant fallback (public schema) — same behavior CrudService had before
// Router existed.
func testRouter(pool *pgxpool.Pool) *tenancy.Router {
	return tenancy.NewSingleDatabaseRouter(pool, secrets.EnvStore{})
}

func testPermissions(pool *pgxpool.Pool) *permission.PermissionService {
	return permission.NewPermissionService(policypg.NewPostgresPolicyStore(testRouter(pool)))
}

func adminContext(tenantID uuid.UUID) *permission.RequestContext {
	return &permission.RequestContext{
		TenantID: tenantID.String(),
		UserID:   uuid.New().String(),
		Roles:    []string{"admin"},
		HasRoles: true,
	}
}

func newCrudService(pool *pgxpool.Pool, entities ...metadata.EntityDefinition) *Service {
	reconcileEntities(pool, entities...)
	reg := metadata.NewMetadataRegistry()
	for _, e := range entities {
		if err := reg.Register(e); err != nil {
			panic(err)
		}
	}
	var ptr atomic.Pointer[metadata.MetadataRegistry]
	ptr.Store(reg)
	return NewService(testRouter(pool), &ptr, testPermissions(pool))
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func boolPtr(b bool) *bool { return &b }

func testOrderEntity() metadata.EntityDefinition {
	amountEq100 := permission.AttributeCondition(
		"amount",
		permission.OpEq,
		permission.LiteralValue(raw(100)),
	)
	resolutionSet := permission.AttributeCondition(
		"resolution",
		permission.OpNeq,
		permission.LiteralValue(raw(nil)),
	)
	return metadata.EntityDefinition{
		Name:      "test.orders",
		Label:     "Order",
		TableName: ordersTable,
		Fields: []metadata.EntityField{
			{Name: "name", Label: "Name", Kind: metadata.KindString, Required: boolPtr(true)},
			{Name: "amount", Label: "Amount", Kind: metadata.KindNumber},
			{
				Name:       "status",
				Label:      "Status",
				Kind:       metadata.KindEnum,
				EnumValues: []string{"draft", "approved", "closed"},
			},
			{Name: "resolution", Label: "Resolution", Kind: metadata.KindString},
			{Name: "closedBy", Label: "Closed By", Kind: metadata.KindString},
		},
		Workflow: &metadata.EntityWorkflow{
			StateField:     "status",
			InitialState:   "draft",
			TerminalStates: []string{"approved"},
			Transitions: []metadata.WorkflowTransition{
				{
					Action: "approve",
					From:   "draft",
					To:     "approved",
					Label:  "Approve",
					Guard:  &amountEq100,
				},
				{
					Action:    "close",
					From:      "approved",
					To:        "closed",
					Label:     "Close",
					Validator: &resolutionSet,
					SetFields: map[string]permission.PolicyValue{
						"closedBy": permission.FromContextValue("userId"),
					},
				},
			},
		},
	}
}

func auditedOrderEntity() metadata.EntityDefinition {
	e := testOrderEntity()
	e.Name = "test.audited_orders"
	e.TableName = auditedOrdersTable
	e.Audit = &metadata.EntityAuditConfig{Enabled: true}
	return e
}

func parentEntity() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.parents",
		Label:     "Parent",
		TableName: parentsTable,
		Fields:    []metadata.EntityField{{Name: "name", Label: "Name", Kind: metadata.KindString}},
	}
}

func childEntity() metadata.EntityDefinition {
	refEntity := "test.parents"
	refDisplay := "name"
	return metadata.EntityDefinition{
		Name:      "test.children",
		Label:     "Child",
		TableName: childrenTable,
		Fields: []metadata.EntityField{
			{
				Name:            "parentId",
				Label:           "Parent",
				Kind:            metadata.KindReference,
				RefEntity:       &refEntity,
				RefDisplayField: &refDisplay,
			},
		},
	}
}

func computedPersonEntity() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.people",
		Label:     "Person",
		TableName: peopleTable,
		Fields: []metadata.EntityField{
			{Name: "firstName", Label: "First Name", Kind: metadata.KindString},
			{Name: "lastName", Label: "Last Name", Kind: metadata.KindString},
			{
				Name: "displayName", Label: "Display Name", Kind: metadata.KindString,
				Computed: &metadata.ComputedSpec{
					Expression: "{firstName} {lastName}",
					DependsOn:  []string{"firstName", "lastName"},
				},
			},
		},
	}
}

func TestFullLifecycleCreateGetUpdateTransitionDelete(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)
	crud := newCrudService(pool, testOrderEntity())

	created, err := crud.Create(
		ctx,
		"test.orders",
		Object{"name": raw("First order"), "amount": raw(50)},
		rc,
		nil,
	)
	require.NoError(t, err, "create failed: %v %+v", err, created)
	require.NoError(t, err)
	require.NotNil(t, created.Status, "expected initial status draft, got %+v", created.Status)
	require.Equal(
		t,
		"draft",
		*created.Status,
		"expected initial status draft, got %+v",
		created.Status,
	)
	require.EqualValues(t, 1, created.Version, "expected version 1, got %d", created.Version)

	// create validation failure: missing required "name"
	bad, err := crud.Create(ctx, "test.orders", Object{"amount": raw(1)}, rc, nil)
	var badErr *Error
	require.ErrorAs(t, err, &badErr)
	require.EqualValues(t, 400, badErr.Status, "expected validation_failed, got %+v", bad)
	require.Equal(t, "validation_failed", badErr.Code, "expected validation_failed, got %+v", bad)
	_, ok := badErr.FieldErrors["name"]
	require.True(t, ok, "expected name in field errors, got %v", badErr.FieldErrors)

	// get
	got, err := crud.Get(ctx, "test.orders", created.ID, rc)
	require.NoError(t, err, "get failed: %v %+v", err, got)
	require.NoError(t, err)
	require.Equal(t, created.ID, got.Record.ID, "id mismatch")
	require.True(t, got.Capabilities.CanUpdate, "expected can_update true")
	require.Len(t, got.Capabilities.Transitions, 1, "got %+v", got.Capabilities.Transitions)
	require.Equal(
		t,
		"approve",
		got.Capabilities.Transitions[0].Action,
		"got %+v",
		got.Capabilities.Transitions,
	)
	require.False(
		t,
		got.Capabilities.Transitions[0].Available,
		"guard requires amount == 100, current is 50",
	)

	// update with stale version -> 409
	stale, err := crud.Update(
		ctx,
		"test.orders",
		created.ID,
		999,
		Object{"amount": raw(100)},
		rc,
		nil,
	)
	var staleErr *Error
	require.ErrorAs(t, err, &staleErr)
	require.EqualValues(t, 409, staleErr.Status, "expected version_conflict, got %+v", stale)
	require.Equal(t, "version_conflict", staleErr.Code, "expected version_conflict, got %+v", stale)

	// update with correct version -> succeeds
	updated, err := crud.Update(
		ctx,
		"test.orders",
		created.ID,
		created.Version,
		Object{"amount": raw(100)},
		rc,
		nil,
	)
	require.NoError(t, err, "update failed: %v %+v", err, updated)
	require.NoError(t, err)
	require.EqualValues(t, 2, updated.Version, "expected version 2, got %d", updated.Version)
	var amount float64
	json.Unmarshal(updated.Data["amount"], &amount)
	require.EqualValues(t, 100, amount, "expected amount 100, got %v", amount)
	var status string
	json.Unmarshal(updated.Data["status"], &status)
	require.Equal(t, "draft", status, "status must not change via update, got %q", status)

	// transition guard now passes
	transitioned, err := crud.Transition(
		ctx,
		"test.orders",
		created.ID,
		"approve",
		updated.Version,
		nil,
		rc,
		nil,
	)
	require.NoError(t, err, "transition failed: %v %+v", err, transitioned)
	require.NoError(t, err)
	require.NotNil(t, transitioned.Status, "expected approved, got %+v", transitioned.Status)
	require.Equal(
		t,
		"approved",
		*transitioned.Status,
		"expected approved, got %+v",
		transitioned.Status,
	)
	require.EqualValues(
		t,
		3,
		transitioned.Version,
		"expected version 3, got %d",
		transitioned.Version,
	)

	// transition again from a now-invalid from-state
	invalid, err := crud.Transition(
		ctx,
		"test.orders",
		created.ID,
		"approve",
		transitioned.Version,
		nil,
		rc,
		nil,
	)
	var invalidErr *Error
	require.ErrorAs(t, err, &invalidErr)
	require.EqualValues(t, 409, invalidErr.Status, "expected invalid_transition, got %+v", invalid)
	require.Equal(
		t,
		"invalid_transition",
		invalidErr.Code,
		"expected invalid_transition, got %+v",
		invalid,
	)

	// delete (soft)
	deleted, err := crud.Delete(ctx, "test.orders", created.ID, transitioned.Version, rc, nil)
	require.NoError(t, err, "delete failed: %v %+v", err, deleted)
	require.NoError(t, err)
	require.EqualValues(t, 4, deleted.Version, "expected version 4, got %d", deleted.Version)

	// get after delete -> 404
	afterDelete, err := crud.Get(ctx, "test.orders", created.ID, rc)
	var afterDeleteErr *Error
	require.ErrorAs(t, err, &afterDeleteErr)
	require.EqualValues(
		t,
		404,
		afterDeleteErr.Status,
		"expected record_not_found, got %+v",
		afterDelete,
	)
	require.Equal(
		t,
		"record_not_found",
		afterDeleteErr.Code,
		"expected record_not_found, got %+v",
		afterDelete,
	)

	var eventCount int64
	pool.QueryRow(ctx, `SELECT count(*) FROM meta_workflow_events WHERE record_id = $1`, created.ID).
		Scan(&eventCount)
	require.EqualValues(t, 1, eventCount, "expected 1 workflow event, got %d", eventCount)

	rows, err := pool.Query(
		ctx,
		`SELECT topic FROM meta_outbox_events WHERE aggregate_id = $1 ORDER BY created_at`,
		created.ID,
	)
	require.NoError(t, err)
	var topics []string
	for rows.Next() {
		var topic string
		rows.Scan(&topic)
		topics = append(topics, topic)
	}
	rows.Close()
	want := []string{
		"test.orders.record.created",
		"test.orders.record.updated",
		"test.orders.workflow.transitioned",
		"test.orders.record.deleted",
	}
	require.Len(t, topics, len(want), "got topics %v, want %v", topics, want)
	for i := range want {
		require.Equal(t, want[i], topics[i], "got topics %v, want %v", topics, want)
	}
}

func TestListReturnsCreatedRecords(t *testing.T) {
	pool := testPool(t)
	tenantA := uuid.New()
	defer cleanupTenant(t, pool, tenantA)
	ctx := context.Background()
	crud := newCrudService(pool, testOrderEntity())

	rcA := adminContext(tenantA)
	for i := 0; i < 3; i++ {
		r, err := crud.Create(ctx, "test.orders", Object{"name": raw("A order")}, rcA, nil)
		require.NoError(t, err, "create failed: %v %+v", err, r)
		require.NoError(t, err)
	}

	listed, err := crud.List(ctx, "test.orders", query.ListInput{Limit: 50}, rcA)
	require.NoError(t, err, "list failed: %v %+v", err, listed)
	require.NoError(t, err)
	require.Len(t, listed.Data, 3, "expected 3 records, got %d", len(listed.Data))
}

func TestUniqueFieldViolationOnADedicatedTableNamesTheField(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS entities")
	pool.Exec(ctx, `DROP TABLE IF EXISTS entities.test_unique_widgets CASCADE`)
	t.Cleanup(
		func() { pool.Exec(context.Background(), `DROP TABLE IF EXISTS entities.test_unique_widgets CASCADE`) },
	)

	entity := metadata.EntityDefinition{
		Name:      "test.unique_widgets",
		Label:     "Unique Widget",
		TableName: "entities.test_unique_widgets",
		Fields: []metadata.EntityField{
			{
				Name:     "sku",
				Label:    "SKU",
				Kind:     metadata.KindString,
				Required: boolPtr(true),
				Unique:   boolPtr(true),
			},
		},
	}
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	rc := adminContext(tenantID)
	crud := newCrudService(pool, entity)

	first, err := crud.Create(ctx, "test.unique_widgets", Object{"sku": raw("SKU-1")}, rc, nil)
	require.NoError(t, err, "first create failed: %v %+v", err, first)
	require.NoError(t, err)
	dup, err := crud.Create(ctx, "test.unique_widgets", Object{"sku": raw("SKU-1")}, rc, nil)
	var dupErr *Error
	require.ErrorAs(t, err, &dupErr)
	require.EqualValues(t, 409, dupErr.Status, "expected unique_violation, got %+v", dup)
	require.Equal(t, "unique_violation", dupErr.Code, "expected unique_violation, got %+v", dup)
	_, ok := dupErr.FieldErrors["sku"]
	require.True(t, ok, "expected sku named in field errors, got %v", dupErr.FieldErrors)
}

func TestCompositeUniqueFieldViolationNamesEveryFieldInTheConstraint(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS entities")
	pool.Exec(ctx, `DROP TABLE IF EXISTS entities.test_unique_list_entries CASCADE`)
	t.Cleanup(func() {
		pool.Exec(
			context.Background(),
			`DROP TABLE IF EXISTS entities.test_unique_list_entries CASCADE`,
		)
	})

	entity := metadata.EntityDefinition{
		Name:      "test.unique_list_entries",
		Label:     "Unique List Entry",
		TableName: "entities.test_unique_list_entries",
		Fields: []metadata.EntityField{
			{Name: "type", Label: "Type", Kind: metadata.KindString, Required: boolPtr(true)},
			{Name: "value", Label: "Value", Kind: metadata.KindString, Required: boolPtr(true)},
		},
		UniqueConstraints: []metadata.EntityUniqueConstraint{{Fields: []string{"type", "value"}}},
	}
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	rc := adminContext(tenantID)
	crud := newCrudService(pool, entity)

	first, err := crud.Create(
		ctx,
		"test.unique_list_entries",
		Object{"type": raw("blacklist"), "value": raw("1.2.3.4")},
		rc,
		nil,
	)
	require.NoError(t, err, "first create failed: %v %+v", err, first)
	require.NoError(t, err)
	dup, err := crud.Create(
		ctx,
		"test.unique_list_entries",
		Object{"type": raw("blacklist"), "value": raw("1.2.3.4")},
		rc,
		nil,
	)
	var dupErr *Error
	require.ErrorAs(t, err, &dupErr)
	require.EqualValues(t, 409, dupErr.Status, "expected unique_violation, got %+v", dup)
	require.Equal(t, "unique_violation", dupErr.Code, "expected unique_violation, got %+v", dup)
	_, ok := dupErr.FieldErrors["type"]
	require.True(t, ok, "expected type named, got %v", dupErr.FieldErrors)
	_, ok = dupErr.FieldErrors["value"]
	require.True(t, ok, "expected value named, got %v", dupErr.FieldErrors)
}

func TestDeleteIsRejectedWhenAnotherRecordStillReferencesItThenSucceedsOnceItIsGone(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)
	crud := newCrudService(pool, parentEntity(), childEntity())

	parent, err := crud.Create(ctx, "test.parents", Object{"name": raw("Acme")}, rc, nil)
	require.NoError(t, err, "create parent failed: %v %+v", err, parent)
	require.NoError(t, err)
	child, err := crud.Create(
		ctx,
		"test.children",
		Object{"parentId": raw(parent.ID.String())},
		rc,
		nil,
	)
	require.NoError(t, err, "create child failed: %v %+v", err, child)
	require.NoError(t, err)

	blocked, err := crud.Delete(ctx, "test.parents", parent.ID, parent.Version, rc, nil)
	var blockedErr *Error
	require.ErrorAs(t, err, &blockedErr)
	require.EqualValues(t, 409, blockedErr.Status, "expected record_referenced, got %+v", blocked)
	require.Equal(
		t,
		"record_referenced",
		blockedErr.Code,
		"expected record_referenced, got %+v",
		blocked,
	)
	_, ok := blockedErr.FieldErrors["test.children.parentId"]
	require.True(
		t,
		ok,
		"expected test.children.parentId blocker named, got %v",
		blockedErr.FieldErrors,
	)

	r, err := crud.Delete(ctx, "test.children", child.ID, child.Version, rc, nil)
	require.NoError(t, err, "delete child failed: %v %+v", err, r)
	require.NoError(t, err)

	unblocked, err := crud.Delete(ctx, "test.parents", parent.ID, parent.Version, rc, nil)
	require.NoError(
		t,
		err,
		"expected delete to succeed once child is gone, got %v %+v",
		err,
		unblocked,
	)
	require.NoError(t, err)
}

func TestListHydratesRelatedDisplayForReferenceFieldsWithDisplayField(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)
	crud := newCrudService(pool, parentEntity(), childEntity())

	parent, err := crud.Create(ctx, "test.parents", Object{"name": raw("Acme Corp")}, rc, nil)
	require.NoError(t, err, "create parent failed: %v %+v", err, parent)
	require.NoError(t, err)
	r, err := crud.Create(
		ctx,
		"test.children",
		Object{"parentId": raw(parent.ID.String())},
		rc,
		nil,
	)
	require.NoError(t, err, "create child failed: %v %+v", err, r)
	require.NoError(t, err)

	listed, err := crud.List(ctx, "test.children", query.ListInput{Limit: 50}, rc)
	require.NoError(t, err, "list failed: %v %+v", err, listed)
	require.NoError(t, err)
	require.Len(t, listed.Data, 1, "expected 1 child, got %d", len(listed.Data))
	require.Equal(
		t,
		"Acme Corp",
		listed.Data[0].RelatedDisplay["parentId"],
		"expected hydrated display value, got %+v",
		listed.Data[0].RelatedDisplay,
	)
}

// Concurrent lists that hydrate a related display must not starve each other of connections: the
// permissions of the related entity are read before the list's transaction, not inside it, so a
// pool no bigger than the number of lists still makes progress (the old code held one connection
// per list and asked for a second, which deadlocked as soon as every connection was held).
func TestConcurrentListsWithRelatedDisplayDoNotExhaustTheConnectionPool(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)
	setup := newCrudService(pool, parentEntity(), childEntity())
	parent, err := setup.Create(ctx, "test.parents", Object{"name": raw("Acme Corp")}, rc, nil)
	require.NoError(t, err)
	_, err = setup.Create(
		ctx,
		"test.children",
		Object{"parentId": raw(parent.ID.String())},
		rc,
		nil,
	)
	require.NoError(t, err)

	cfg := pool.Config().Copy()
	cfg.MaxConns = 3
	small, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer small.Close()
	crud := newCrudService(small, parentEntity(), childEntity())

	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	const lists = 12
	errs := make(chan error, lists)
	for i := 0; i < lists; i++ {
		go func() {
			res, err := crud.List(callCtx, "test.children", query.ListInput{Limit: 50}, rc)
			if err == nil &&
				(len(res.Data) != 1 || res.Data[0].RelatedDisplay["parentId"] != "Acme Corp") {
				err = errors.New("the related display was not hydrated")
			}
			errs <- err
		}()
	}
	for i := 0; i < lists; i++ {
		require.NoError(t, <-errs)
	}
}

func TestComputedFieldIsRecalculatedOnCreateAndUpdate(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)
	crud := newCrudService(pool, computedPersonEntity())

	created, err := crud.Create(
		ctx,
		"test.people",
		Object{"firstName": raw("Ada"), "lastName": raw("Lovelace")},
		rc,
		nil,
	)
	require.NoError(t, err, "create failed: %v %+v", err, created)
	require.NoError(t, err)
	var displayName string
	json.Unmarshal(created.Data["displayName"], &displayName)
	require.Equal(
		t,
		"Ada Lovelace",
		displayName,
		"expected computed displayName, got %q",
		displayName,
	)

	updated, err := crud.Update(
		ctx,
		"test.people",
		created.ID,
		created.Version,
		Object{"lastName": raw("Byron")},
		rc,
		nil,
	)
	require.NoError(t, err, "update failed: %v %+v", err, updated)
	require.NoError(t, err)
	json.Unmarshal(updated.Data["displayName"], &displayName)
	require.Equal(
		t,
		"Ada Byron",
		displayName,
		"expected recomputed displayName, got %q",
		displayName,
	)
}

func TestAuditedEntityWritesAreRecordedAndUnauditedEntityWritesAreNot(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)

	reg := metadata.NewMetadataRegistry()
	for _, e := range []metadata.EntityDefinition{testOrderEntity(), auditedOrderEntity()} {
		reconcileEntities(pool, e)
		require.NoError(t, reg.Register(e))
	}
	var ptr atomic.Pointer[metadata.MetadataRegistry]
	ptr.Store(reg)
	store := audit.NewPostgresStore(pool)
	crud := WithAudit(testRouter(pool), &ptr, testPermissions(pool), store)

	unaudited, err := crud.Create(ctx, "test.orders", Object{"name": raw("plain")}, rc, nil)
	require.NoError(t, err, "create failed: %v %+v", err, unaudited)
	require.NoError(t, err)
	audited, err := crud.Create(ctx, "test.audited_orders", Object{"name": raw("audited")}, rc, nil)
	require.NoError(t, err, "create failed: %v %+v", err, audited)
	require.NoError(t, err)

	// The entry is in the outbox from the moment the write commits; the drain puts it in the chain.
	var queued int64
	pool.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND aggregate_id = $2`, audit.Topic, audited.ID).
		Scan(&queued)
	require.EqualValues(
		t,
		1,
		queued,
		"the audited write left its entry in the outbox, in its own transaction",
	)
	require.NoError(t, audit.DrainAll(ctx, pool, store))

	var plainCount, auditedCount int64
	pool.QueryRow(ctx, `SELECT count(*) FROM meta_audit_trail_entries WHERE record_id = $1`, unaudited.ID).
		Scan(&plainCount)
	pool.QueryRow(ctx, `SELECT count(*) FROM meta_audit_trail_entries WHERE record_id = $1`, audited.ID).
		Scan(&auditedCount)
	require.EqualValues(
		t,
		0,
		plainCount,
		"expected no audit row for unaudited entity, got %d",
		plainCount,
	)
	require.EqualValues(
		t,
		1,
		auditedCount,
		"expected exactly 1 audit row for audited entity, got %d",
		auditedCount,
	)

	page, err := crud.ListAuditEvents(ctx, "test.audited_orders", audited.ID, AuditQuery{}, rc)
	require.NoError(t, err, "list audit events failed: %v %+v", err, page)
	require.Len(t, page.Data, 1, "got %+v", page.Data)
	require.Equal(t, "create", page.Data[0].Action, "got %+v", page.Data)
	require.Nil(t, page.NextCursor)
}

// A child entity that declares Audit.Parent writes its parent into each entry, and the parent's
// history with IncludeChildren shows the child's entries too — after the child is deleted as
// well — one cursor page at a time.
func TestAuditParentHistoryIncludesChildrenAndPages(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)

	parent := parentEntity()
	parent.Audit = &metadata.EntityAuditConfig{Enabled: true}
	child := childEntity()
	child.Fields = append(child.Fields, metadata.EntityField{
		Name:  "note",
		Label: "Note",
		Kind:  metadata.KindString,
	})
	child.Audit = &metadata.EntityAuditConfig{
		Enabled: true,
		Parent:  "parentId",
	}
	require.NoError(t, metadata.Validate(child))

	reg := metadata.NewMetadataRegistry()
	for _, e := range []metadata.EntityDefinition{parent, child} {
		reconcileEntities(pool, e)
		require.NoError(t, reg.Register(e))
	}
	var ptr atomic.Pointer[metadata.MetadataRegistry]
	ptr.Store(reg)
	store := audit.NewPostgresStore(pool)
	crud := WithAudit(testRouter(pool), &ptr, testPermissions(pool), store)

	p, err := crud.Create(ctx, "test.parents", Object{"name": raw("zone")}, rc, nil)
	require.NoError(t, err)
	c, err := crud.Create(
		ctx,
		"test.children",
		Object{"parentId": raw(p.ID.String()), "note": raw("a")},
		rc,
		nil,
	)
	require.NoError(t, err)
	c, err = crud.Update(ctx, "test.children", c.ID, c.Version, Object{"note": raw("b")}, rc, nil)
	require.NoError(t, err)
	_, err = crud.Delete(ctx, "test.children", c.ID, c.Version, rc, nil)
	require.NoError(t, err)
	require.NoError(t, audit.DrainAll(ctx, pool, store))

	own, err := crud.ListAuditEvents(ctx, "test.parents", p.ID, AuditQuery{}, rc)
	require.NoError(t, err)
	require.Len(t, own.Data, 1, "without IncludeChildren, only the parent's own entry")

	all, err := crud.ListAuditEvents(
		ctx,
		"test.parents",
		p.ID,
		AuditQuery{IncludeChildren: true},
		rc,
	)
	require.NoError(t, err)
	require.Len(
		t,
		all.Data,
		4,
		"parent create + child create/update/delete, the deleted child included",
	)
	require.Equal(t, "delete", all.Data[0].Action, "newest first")
	require.Equal(t, "test.children", all.Data[0].Entity)
	require.Equal(t, "test.parents", *all.Data[0].ParentEntity)
	require.Equal(t, p.ID, *all.Data[0].ParentID)

	first, err := crud.ListAuditEvents(ctx, "test.parents", p.ID, AuditQuery{
		IncludeChildren: true,
		Limit:           3,
	}, rc)
	require.NoError(t, err)
	require.Len(t, first.Data, 3)
	require.NotNil(t, first.NextCursor)
	rest, err := crud.ListAuditEvents(ctx, "test.parents", p.ID, AuditQuery{
		IncludeChildren: true,
		Limit:           3,
		Cursor:          first.NextCursor,
	}, rc)
	require.NoError(t, err)
	require.Len(t, rest.Data, 1)
	require.Equal(t, "test.parents", rest.Data[0].Entity, "the oldest entry is the parent's create")
	require.Nil(t, rest.NextCursor)

	updates, err := crud.ListAuditEvents(ctx, "test.parents", p.ID, AuditQuery{
		IncludeChildren: true,
		Actions:         []string{"update"},
	}, rc)
	require.NoError(t, err)
	require.Len(t, updates.Data, 1)

	bad := "not-a-cursor"
	_, err = crud.ListAuditEvents(ctx, "test.parents", p.ID, AuditQuery{Cursor: &bad}, rc)
	var se *Error
	require.ErrorAs(t, err, &se)
	require.Equal(t, errcode.InvalidCursor, se.Code)
}

func apiKeyEntity() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.api_keys",
		Label:     "API key",
		TableName: apiKeysTable,
		Fields: []metadata.EntityField{
			{Name: "name", Label: "Name", Kind: metadata.KindString},
			{
				Name:   "lastUsedAt",
				Label:  "Last used",
				Kind:   metadata.KindDatetime,
				System: boolPtr(true),
			},
		},
		Audit: &metadata.EntityAuditConfig{Enabled: true},
	}
}

// System fields: users cannot write them, SetSystemFields writes them without bumping version,
// emitting outbox or auditing, and a later user Update keeps the stored system value.
func TestSystemFieldsAreWrittenOnlyBySetSystemFieldsWithoutVersionBumpOrAudit(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	rc := adminContext(tenantID)

	reg := metadata.NewMetadataRegistry()
	reconcileEntities(pool, apiKeyEntity())
	require.NoError(t, reg.Register(apiKeyEntity()))
	var ptr atomic.Pointer[metadata.MetadataRegistry]
	ptr.Store(reg)
	crud := WithAudit(testRouter(pool), &ptr, testPermissions(pool), audit.NewPostgresStore(pool))

	rejected, err := crud.Create(
		ctx,
		"test.api_keys",
		Object{"name": raw("ci"), "lastUsedAt": raw("2026-01-01T00:00:00Z")},
		rc,
		nil,
	)
	var rejectedErr *Error
	require.ErrorAs(t, err, &rejectedErr)
	require.NotNil(
		t,
		rejectedErr.FieldErrors["lastUsedAt"],
		"create with a system field must be rejected: %v %+v",
		err,
		rejected,
	)
	created, err := crud.Create(ctx, "test.api_keys", Object{"name": raw("ci")}, rc, nil)
	require.NoError(t, err, "create failed: %v %+v", err, created)
	require.NoError(t, err)
	id, versionBefore := created.ID, created.Version

	countAudit := func() int64 {
		var n int64
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND aggregate_id = $2`, audit.Topic, id).
			Scan(&n)
		return n
	}
	countOutbox := func() int64 {
		var n int64
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events WHERE aggregate_id = $1`, id).
			Scan(&n)
		return n
	}
	auditBefore, outboxBefore := countAudit(), countOutbox()

	found, err := crud.SetSystemFields(
		ctx,
		tenantID,
		"test.api_keys",
		id,
		Object{"lastUsedAt": raw("2026-11-06T10:00:00Z")},
	)
	require.NoError(t, err, "SetSystemFields: found=%v err=", found)
	require.True(t, found, "SetSystemFields: found=%v err=%v", found, err)
	_, err = crud.SetSystemFields(ctx, tenantID, "test.api_keys", id, Object{"name": raw("x")})
	require.Error(t, err, "SetSystemFields must refuse a non-system field")
	got, err := crud.Get(ctx, "test.api_keys", id, rc)
	require.NoError(t, err, "get failed: %v %+v", err, got)
	require.NoError(t, err)
	require.Equal(
		t,
		versionBefore,
		got.Record.Version,
		"version must not change: before %d after %d",
		versionBefore,
		got.Record.Version,
	)
	// A datetime column reads back in Postgres's own ISO form (offset, not Z); it is the same instant.
	require.Equal(
		t,
		`"2026-11-06T10:00:00+00:00"`,
		string(got.Record.Data["lastUsedAt"]),
		"got %s",
		got.Record.Data["lastUsedAt"],
	)
	require.Equal(
		t,
		auditBefore,
		countAudit(),
		"SetSystemFields must not audit or emit outbox events",
	)
	require.Equal(
		t,
		outboxBefore,
		countOutbox(),
		"SetSystemFields must not audit or emit outbox events",
	)

	_, err = crud.Update(
		ctx,
		"test.api_keys",
		id,
		versionBefore,
		Object{"lastUsedAt": raw("2020-01-01T00:00:00Z")},
		rc,
		nil,
	)
	var rErr *Error
	require.ErrorAs(t, err, &rErr)
	// A system write before the user's update must survive it. (The interleaved case, a system
	// write landing between Update's precheck read and its UPDATE, is covered by the UPDATE's own
	// SQL re-reading system keys from the stored row; it is not deterministic enough to race here.)
	_, err = crud.SetSystemFields(
		ctx,
		tenantID,
		"test.api_keys",
		id,
		Object{"lastUsedAt": raw("2026-11-06T11:00:00Z")},
	)
	require.NoError(t, err)
	updated, err := crud.Update(
		ctx,
		"test.api_keys",
		id,
		versionBefore,
		Object{"name": raw("ci-renamed")},
		rc,
		nil,
	)
	require.NoError(t, err, "update failed: %v %+v", err, updated)
	require.NoError(t, err)
	require.Equal(
		t,
		`"2026-11-06T11:00:00+00:00"`,
		string(updated.Data["lastUsedAt"]),
		"user update must keep the stored system value, got %s",
		updated.Data["lastUsedAt"],
	)
}
