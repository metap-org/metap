package tenancy

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MemoryRegistry is a TenantRegistry held in memory: for tests, and for a deployment whose few tenants are
// fixed at start. An id it does not know is routed like an unregistered tenant (nil routing).
type MemoryRegistry struct {
	mu sync.RWMutex
	m  map[uuid.UUID]TenantRouting
}

func NewMemoryRegistry() *MemoryRegistry { return &MemoryRegistry{m: map[uuid.UUID]TenantRouting{}} }

// Set registers (or replaces) a tenant.
func (r *MemoryRegistry) Set(id uuid.UUID, routing TenantRouting) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[id] = routing
}

// Delete forgets a tenant.
func (r *MemoryRegistry) Delete(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, id)
}

func (r *MemoryRegistry) Get(_ context.Context, id uuid.UUID) (*TenantRouting, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.m[id]
	if !ok {
		return nil, nil
	}
	return &t, nil
}

// List implements TenantLister.
func (r *MemoryRegistry) List(context.Context) ([]TenantSummary, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]TenantSummary, 0, len(r.m))
	for id, t := range r.m {
		out = append(out, TenantSummary{
			ID:       id,
			Strategy: t.Strategy,
			Status:   t.Status,
		})
	}
	return out, nil
}

// MemoryLifecycle is a WorkspaceLifecycle held in memory, for tests and for a deployment that wants to
// stub the tenancy service out. It records deletions rather than carrying them out.
type MemoryLifecycle struct {
	mu       sync.Mutex
	names    map[uuid.UUID]string
	hosts    map[string]uuid.UUID
	deletion map[uuid.UUID]time.Time
}

func NewMemoryLifecycle() *MemoryLifecycle {
	return &MemoryLifecycle{
		names:    map[uuid.UUID]string{},
		hosts:    map[string]uuid.UUID{},
		deletion: map[uuid.UUID]time.Time{},
	}
}

// SetName sets a workspace's display name.
func (l *MemoryLifecycle) SetName(tenant uuid.UUID, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names[tenant] = name
}

// SetHostname makes host (already normalised) resolve to tenant.
func (l *MemoryLifecycle) SetHostname(host string, tenant uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hosts[host] = tenant
}

// DeletionAt is when the workspace's deletion takes effect, false when none is scheduled.
func (l *MemoryLifecycle) DeletionAt(tenant uuid.UUID) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, ok := l.deletion[tenant]
	return at, ok
}

var errAlreadyScheduled = fmt.Errorf("%w: a deletion is already scheduled", ErrWrongState)
var errNotScheduled = fmt.Errorf("%w: no deletion is scheduled", ErrWrongState)

func (l *MemoryLifecycle) RequestDeletion(
	_ context.Context,
	tenant uuid.UUID,
	now time.Time,
	retention time.Duration,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.deletion[tenant]; ok {
		return errAlreadyScheduled
	}
	l.deletion[tenant] = now.Add(retention)
	return nil
}

func (l *MemoryLifecycle) CancelDeletion(_ context.Context, tenant uuid.UUID, _ time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.deletion[tenant]; !ok {
		return errNotScheduled
	}
	delete(l.deletion, tenant)
	return nil
}

func (l *MemoryLifecycle) Name(_ context.Context, tenant uuid.UUID) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.names[tenant]
}

func (l *MemoryLifecycle) TenantForHostname(
	_ context.Context,
	host string,
) (uuid.UUID, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	id, ok := l.hosts[host]
	return id, ok, nil
}
