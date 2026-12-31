package identity

import (
	"context"

	"github.com/google/uuid"
)

// membersChanged is what OnMembersChanged set; nil does nothing.
var membersChanged func(ctx context.Context, db DBTX, tenant uuid.UUID) error

// OnMembersChanged has f called whenever a member is added, joins, is enabled, disabled or removed, with the
// connection or the transaction that did it. Set it once, before the service answers anything.
func OnMembersChanged(f func(ctx context.Context, db DBTX, tenant uuid.UUID) error) {
	membersChanged = f
}

func tellMembersChanged(ctx context.Context, db DBTX, tenant uuid.UUID) error {
	if membersChanged == nil {
		return nil
	}
	return membersChanged(ctx, db, tenant)
}

// People are the members who are persons, active or invited: their addresses and status.
func People(ctx context.Context, db DBTX) (map[string]string, error) {
	rows, err := db.Query(ctx, `SELECT lower(email), status FROM meta_users
		WHERE deleted_at IS NULL AND status IN ('active', 'invited') AND auth_provider NOT IN ($1, $2)`,
		ServiceAccountProvider, ServicePrincipalProvider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	people := map[string]string{}
	for rows.Next() {
		var email, status string
		if err := rows.Scan(&email, &status); err != nil {
			return nil, err
		}
		people[email] = status
	}
	return people, rows.Err()
}
