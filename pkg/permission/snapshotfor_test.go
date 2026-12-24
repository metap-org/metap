package permission

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type loader struct {
	rows  []PolicyRow
	err   error
	loads int
}

func (l *loader) LoadSnapshot(context.Context, uuid.UUID, string) (*PermissionSnapshot, error) {
	l.loads++
	return PermissionSnapshotFromRows(l.rows), l.err
}

// hostile is every kind of policy there is, each refusing somebody or depending on the record.
func hostile() []PolicyRow {
	onRecord := PolicyCondition{Attribute: "owner.name", Op: OpEq, isLeaf: true}
	var rows []PolicyRow
	for _, action := range append(EntityActionNames(), "write", TransitionActionPolicy("approve")) {
		for _, field := range []string{"", "name"} {
			for _, subject := range []string{"context", "record"} {
				for _, effect := range []PolicyEffect{EffectAllow, EffectDeny} {
					for _, role := range []string{"", RoleAdmin, "editor"} {
						row := PolicyRow{
							Entity:   "test.orders",
							Action:   action,
							Field:    field,
							Subject:  subject,
							Effect:   effect,
							Roles:    []string{role},
							HasRoles: role != "",
						}
						rows = append(rows, row)
						if subject == "record" {
							row.Condition = &onRecord
							rows = append(rows, row)
						}
					}
				}
			}
		}
	}
	return rows
}

// SnapshotFor gives an admin an empty snapshot. That is right only while no answer of a snapshot
// depends on a policy for an admin, so a new method belongs in this list.
func answers(s *PermissionSnapshot, rc *RequestContext) map[string]any {
	const entity = "test.orders"
	record := rec(map[string]any{"name": "a", "zoneId": "z1", "owner": "o1"})
	bindings := []ScopeBinding{{Type: "zone", Field: "zoneId"}}
	out := map[string]any{
		"transition": s.CanTransitionAction(rc, entity, "approve"),
		"stateful":   s.RecordStateDependentReadFields(rc),
		"readable":   s.FilterReadableFields(rc, record),
		"writable":   s.WritableFields(rc, []string{"name", "zoneId"}, record, true),
		"assert":     s.AssertWritableFields(rc, []string{"name"}, record, true),
		"create":     s.CanCreateInScope(rc, entity, bindings, record),
	}
	for _, action := range AllEntityActions {
		name := action.String() + " "
		out[name+"entity"] = s.CanPerformEntityAction(rc, entity, action)
		out[name+"condition"] = s.CanPerformRecordCondition(rc, record, action)
		out[name+"stateful"] = s.RecordAccessIsStateDependent(rc, action)
		for _, id := range []string{"z1", "z2"} {
			record["zoneId"], _ = json.Marshal(id)
			out[name+"record "+id] = s.CanAccessRecord(
				rc, entity, bindings, "r1", record, action, "approve")
		}
		// The groups only add to what the tenant-wide group reaches, which for an admin is everything.
		plan, scoped := s.PlanAccess(rc, entity, action)
		out[name+"wide"] = []bool{plan.Wide, scoped}
	}
	return out
}

func TestNoPolicyChangesAnAnswerForAnAdmin(t *testing.T) {
	granted := func(rc *RequestContext, scope string) *RequestContext {
		rc.ApplyOAuthGrant(scope, "client", true)
		return rc
	}
	inZone := ScopedRole{Role: "editor", ScopeType: "zone", ScopeID: "z1"}
	for name, rc := range map[string]*RequestContext{
		"plain":               stateCtx(RoleAdmin),
		"with another role":   stateCtx("editor", RoleAdmin),
		"with a scoped role":  scopedCtx([]string{RoleAdmin}, inZone),
		"behind a read token": granted(stateCtx(RoleAdmin), "read:test.orders"),
		"scoped, read token":  granted(scopedCtx([]string{RoleAdmin}, inZone), "read:test.orders"),
		"token for another":   granted(stateCtx(RoleAdmin), "write:test.other"),
	} {
		t.Run(name, func(t *testing.T) {
			from := &loader{rows: hostile()}
			got, err := SnapshotFor(t.Context(), from, rc, uuid.New(), "test.orders")
			require.NoError(t, err)
			require.Zero(t, from.loads)
			require.Equal(t, answers(PermissionSnapshotFromRows(hostile()), rc), answers(got, rc))
		})
	}
}

func TestEverybodyElseGetsThePolicies(t *testing.T) {
	for name, rc := range map[string]*RequestContext{
		"a role":            stateCtx("editor"),
		"no role":           {},
		"admin in one zone": scopedCtx(nil, ScopedRole{Role: RoleAdmin, ScopeType: "zone", ScopeID: "z1"}),
	} {
		from := &loader{rows: hostile()}
		got, err := SnapshotFor(t.Context(), from, rc, uuid.New(), "test.orders")
		require.NoError(t, err, name)
		require.Equal(t, 1, from.loads, name)
		require.NotEmpty(t, got.GetRecordPolicies(ActionRead), name)

		from.err = errors.New("away")
		_, err = SnapshotFor(t.Context(), from, rc, uuid.New(), "test.orders")
		require.ErrorIs(t, err, from.err, name)
	}
}
