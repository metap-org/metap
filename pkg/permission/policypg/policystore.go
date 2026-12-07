// Router-backed permission.PolicyStore implementation. Lives here rather than in the permission
// package purely to avoid a dependency cycle.
// Routes every query through Router.Begin(tenantID) instead of a fixed pool — a DedicatedDb-
// strategy tenant's policies table lives only in that tenant's own database.
package policypg

import (
	"context"
	"encoding/json"

	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/tenancy"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/metap-org/metap/pkg/permission"
)

const policyColumns = `id, entity, action, field, subject, roles, condition, created_by, effect`

type PostgresPolicyStore struct {
	router *tenancy.Router
}

const selectClause = "SELECT "

func NewPostgresPolicyStore(router *tenancy.Router) *PostgresPolicyStore {
	return &PostgresPolicyStore{router: router}
}

func scanPolicyRow(row pgx.Row, tenantID uuid.UUID) (permission.PolicyRow, error) {
	p := permission.PolicyRow{TenantID: tenantID}
	var field *string
	var rolesRaw, conditionRaw []byte
	var effectCol string
	if err := row.Scan(
		&p.ID,
		&p.Entity,
		&p.Action,
		&field,
		&p.Subject,
		&rolesRaw,
		&conditionRaw,
		&p.CreatedBy,
		&effectCol,
	); err != nil {
		return permission.PolicyRow{}, err
	}
	if field != nil {
		p.Field = *field
	}
	if rolesRaw != nil {
		if err := json.Unmarshal(rolesRaw, &p.Roles); err != nil {
			return permission.PolicyRow{}, err
		}
		p.HasRoles = true
	}
	if conditionRaw != nil {
		var cond permission.PolicyCondition
		if err := json.Unmarshal(conditionRaw, &cond); err != nil {
			return permission.PolicyRow{}, err
		}
		p.Condition = &cond
	}
	p.Effect = permission.ParsePolicyEffect(effectCol)
	return p, nil
}

func scanPolicyRows(rows pgx.Rows, tenantID uuid.UUID) ([]permission.PolicyRow, error) {
	defer rows.Close()
	// make(..., 0), not var out []permission.PolicyRow — a nil Go slice marshals to JSON null, not [].
	out := make([]permission.PolicyRow, 0)
	for rows.Next() {
		p, err := scanPolicyRow(rows, tenantID)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PostgresPolicyStore) FindContextPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity, action string,
) ([]permission.PolicyRow, error) {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(
		ctx,
		selectClause+policyColumns+" FROM meta_policies WHERE entity = $1 AND action = $2 AND field IS NULL AND subject = 'context'",
		entity,
		action,
	)
	if err != nil {
		return nil, err
	}
	out, err := scanPolicyRows(rows, tenantID)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

// LoadContextPolicies returns every entity-level policy of a tenant (no field, subject "context"),
// for every entity, action and virtual resource: the rows FindContextPolicies returns one
// (entity, action) at a time. permission.MatrixStore holds them in memory.
func (s *PostgresPolicyStore) LoadContextPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
) ([]permission.PolicyRow, error) {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(
		ctx,
		selectClause+policyColumns+" FROM meta_policies WHERE field IS NULL AND subject = 'context'",
	)
	if err != nil {
		return nil, err
	}
	out, err := scanPolicyRows(rows, tenantID)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *PostgresPolicyStore) LoadAllPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
) ([]permission.PolicyRow, error) {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(
		ctx,
		selectClause+policyColumns+" FROM meta_policies WHERE entity = $1",
		entity,
	)
	if err != nil {
		return nil, err
	}
	out, err := scanPolicyRows(rows, tenantID)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *PostgresPolicyStore) FindExplainPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity, action string,
	opts permission.ExplainOptions,
) ([]permission.PolicyRow, error) {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var rows pgx.Rows
	if opts.Field != "" {
		rows, err = tx.Query(
			ctx,
			selectClause+policyColumns+" FROM meta_policies WHERE entity = $1 AND action = $2 AND field = $3",
			entity,
			action,
			opts.Field,
		)
	} else {
		subject := permission.SubjectContext
		if opts.Subject != nil {
			subject = *opts.Subject
		}
		rows, err = tx.Query(
			ctx,
			selectClause+policyColumns+" FROM meta_policies WHERE entity = $1 AND action = $2 AND field IS NULL AND subject = $3",
			entity,
			action,
			subject.String(),
		)
	}
	if err != nil {
		return nil, err
	}
	out, err := scanPolicyRows(rows, tenantID)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *PostgresPolicyStore) ListPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
	hasEntity bool,
) ([]permission.PolicyRow, error) {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var rows pgx.Rows
	if hasEntity {
		rows, err = tx.Query(
			ctx,
			selectClause+policyColumns+" FROM meta_policies WHERE entity = $1",
			entity,
		)
	} else {
		rows, err = tx.Query(ctx, selectClause+policyColumns+" FROM meta_policies")
	}
	if err != nil {
		return nil, err
	}
	out, err := scanPolicyRows(rows, tenantID)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *PostgresPolicyStore) CreatePolicy(
	ctx context.Context,
	tenantID uuid.UUID,
	in permission.NewPolicy,
) (permission.PolicyRow, error) {
	entity, action, roles, hasRoles, condition, createdBy, field, subject, effect := in.Entity, in.Action, in.Roles, in.HasRoles, in.Condition, in.CreatedBy, in.Field, in.Subject, in.Effect
	subj := permission.SubjectContext
	if subject != nil {
		subj = *subject
	}
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return permission.PolicyRow{}, err
	}
	defer tx.Rollback(ctx)

	var rolesJSON, condJSON []byte
	if hasRoles {
		rolesJSON, _ = json.Marshal(roles)
	}
	if condition != nil {
		condJSON, _ = json.Marshal(condition)
	}
	var fieldArg *string
	if field != "" {
		fieldArg = &field
	}

	// Every role a policy names is in the tenant's role catalog (roadmap 114).
	if hasRoles {
		if err := rolestore.EnsureRoles(ctx, tx, tenantID, roles, createdBy); err != nil {
			return permission.PolicyRow{}, err
		}
	}
	row := tx.QueryRow(
		ctx,
		"INSERT INTO meta_policies (entity, action, roles, condition, created_by, field, subject, effect) "+
			"VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING "+policyColumns,
		entity,
		action,
		rolesJSON,
		condJSON,
		createdBy,
		fieldArg,
		subj.String(),
		effect.String(),
	)
	p, err := scanPolicyRow(row, tenantID)
	if err != nil {
		return permission.PolicyRow{}, err
	}
	return p, tx.Commit(ctx)
}

func (s *PostgresPolicyStore) DeletePolicy(ctx context.Context, tenantID, id uuid.UUID) error {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "DELETE FROM meta_policies WHERE id = $1", id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PostgresPolicyStore) SyncBasicPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
	grants []permission.RoleActionGrant,
	createdBy *uuid.UUID,
) ([]permission.PolicyRow, error) {
	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// Delete every existing basic-shaped row for this entity — matches isBasicShapedRow on the
	// frontend exactly, so this can never touch an Advanced-tab row.
	if _, err := tx.Exec(
		ctx,
		"DELETE FROM meta_policies WHERE entity = $1 AND condition IS NULL AND field IS NULL AND subject = 'context' AND effect = 'allow'",
		entity,
	); err != nil {
		return nil, err
	}

	named := make([]string, 0, len(grants))
	for _, g := range grants {
		if g.HasRole {
			named = append(named, g.Role)
		}
	}
	if err := rolestore.EnsureRoles(ctx, tx, tenantID, named, createdBy); err != nil {
		return nil, err
	}

	out := make([]permission.PolicyRow, 0)
	for _, g := range grants {
		var rolesJSON []byte
		if g.HasRole {
			rolesJSON, _ = json.Marshal([]string{g.Role})
		}
		row := tx.QueryRow(
			ctx,
			"INSERT INTO meta_policies (entity, action, roles, condition, created_by, field, subject, effect) "+
				"VALUES ($1, $2, $3, NULL, $4, NULL, 'context', 'allow') RETURNING "+policyColumns,
			entity,
			g.Action,
			rolesJSON,
			createdBy,
		)
		p, err := scanPolicyRow(row, tenantID)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, tx.Commit(ctx)
}
