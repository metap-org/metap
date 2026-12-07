//go:build integration

// Integration tests: the audit trail of writes, parent history and system fields.

package action

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/metadata"
)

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
