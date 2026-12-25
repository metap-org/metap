package authctx

import (
	"sync"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/permission"
)

// Versions makes what is held in memory of a tenant's roles and policies end with the next request after
// a change, also after one that another process made. The database counts the changes
// (meta_permission_version, in the transaction of the change), and the check of a login session, which
// every request does anyway, reads the number with it. So this costs no statement.
//
// It is for a service that keeps accounts and permissions in the same database. A request with an API key
// or without an account does not look, and there the time to live of the caches counts.
type Versions struct {
	roles    *RolesCache
	policies permission.PolicyStore

	mu   sync.Mutex
	last map[uuid.UUID]int64
}

func NewVersions(roles *RolesCache, policies permission.PolicyStore) *Versions {
	return &Versions{roles: roles, policies: policies, last: map[uuid.UUID]int64{}}
}

// seen drops what is held of tenant when version is another than the last request saw. It can be lower: after
// a restore of the database, or when requests arrive here in another order than they read. Dropping too
// often only costs a read.
func (v *Versions) seen(tenant uuid.UUID, version int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if last, known := v.last[tenant]; known && version == last {
		return
	}
	v.last[tenant] = version
	// Under the lock, so that nobody who read this version goes on with what is older. The first time
	// too: something may have been loaded before.
	v.roles.InvalidateTenant(tenant)
	if matrix, ok := v.policies.(*permission.MatrixStore); ok {
		matrix.InvalidateTenant(tenant)
	}
}
