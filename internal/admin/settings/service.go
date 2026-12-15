// Package settings is the tiered platform configuration (package config) as an administrator sees it,
// as an administrative slice. A platform admin reads and sets the platform-writable keys (fleet-wide,
// and the default a tenant may override); a tenant admin sets its own Tenant-tier overrides; any
// member reads the effective values. The tenant is always the caller's own, never a request field.
// types.go, rules.go (the audit diff, level names, error mapping, the wire items), the repository interface (the
// port over config.Store) with its adapter, and this file.
package settings

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
)

// TenantEntry is a Tenant-tier key with the value one tenant sees, and whether it set that itself.
type TenantEntry struct {
	Def        *config.KeyDef
	Value      json.RawMessage
	Overridden bool
}

// SettingRepository is the tiered configuration as the slice needs it (package config holds the registry, the
// validation and the snapshots; PgSettingRepository adapts it). Errors are *config.Error, which mapErr turns into
// the platform envelope.
type SettingRepository interface {
	// TenantView is every Tenant-tier key with the value the tenant sees.
	TenantView(ctx context.Context, tenant uuid.UUID) []TenantEntry
	// TenantValue is the value the tenant sees for a key (nil for a key the registry does not know).
	TenantValue(ctx context.Context, tenant uuid.UUID, key string) json.RawMessage
	// SetTenant and ResetTenant write the tenant's own override, on the tenant's database.
	SetTenant(ctx context.Context, tenant uuid.UUID, key string, value json.RawMessage) error
	ResetTenant(ctx context.Context, tenant uuid.UUID, key string) error
	// DefaultFor is what a key reads back once the tenant's override is gone: the declared default.
	DefaultFor(key string) json.RawMessage
}

// TenantScoper says which tenant a request acts in (permission.PermissionService does).
type TenantScoper interface {
	ScopedTenant(rc *permission.RequestContext) (uuid.UUID, error)
}

type Service struct {
	repo    SettingRepository
	scope   TenantScoper
	journal kernel.Journal
}

// New is the service over store; deps carry the audit sink and store, and the clock.
func New(repo SettingRepository, scope TenantScoper, journal kernel.Journal) *Service {
	return &Service{
		repo:    repo,
		scope:   scope,
		journal: journal,
	}
}

// change runs fn (the write) and records it: atomically with a sink, on the tenant's own database,
// else write-then-record.
func (s *Service) change(ctx context.Context, c kernel.Caller, entity, key string,
	fn func(ctx context.Context) (before, after json.RawMessage, err error)) error {
	body := func(ctx context.Context) (map[string][2]any, error) {
		before, after, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		return diff(key, before, after), nil
	}
	id := kernel.NamedID("config", key)
	return s.journal.ChangeInTenant(ctx, c, entity, id, audit.ActionUpdate, body)
}

// ListTenant is open to any member: every key shapes what the app looks like or how long a session
// lasts for the person reading it. Writing is admin-only.
func (s *Service) ListTenant(ctx context.Context) (*TenantConfigList, error) {
	rc, err := kernel.Principal(ctx)
	if err != nil {
		return nil, err
	}
	tenant, err := s.scope.ScopedTenant(rc)
	if err != nil {
		return nil, err
	}
	return &TenantConfigList{Data: tenantItems(s.repo.TenantView(ctx, tenant))}, nil
}

func (s *Service) SetTenant(
	ctx context.Context,
	req *SetConfigRequest,
) (*TenantConfigResult, error) {
	c, tenant, err := s.tenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	err = s.change(
		ctx,
		c,
		AuditEntityTenant,
		req.Key,
		func(ctx context.Context) (json.RawMessage, json.RawMessage, error) {
			before := s.repo.TenantValue(ctx, tenant, req.Key)
			if err := s.repo.SetTenant(ctx, tenant, req.Key, req.Value); err != nil {
				return nil, nil, mapErr(err)
			}
			return before, req.Value, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return &TenantConfigResult{Data: &TenantConfigSet{
		Key:        req.Key,
		Value:      req.Value,
		Overridden: true,
	}}, nil
}

// ResetTenant clears this tenant's override. The key then reads back the fleet default a platform
// admin set, or the value declared in Go: never null.
func (s *Service) ResetTenant(
	ctx context.Context,
	req *ConfigKeyRequest,
) (*TenantConfigResult, error) {
	c, tenant, err := s.tenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var now json.RawMessage
	err = s.change(
		ctx,
		c,
		AuditEntityTenant,
		req.Key,
		func(ctx context.Context) (json.RawMessage, json.RawMessage, error) {
			before := s.repo.TenantValue(ctx, tenant, req.Key)
			if err := s.repo.ResetTenant(ctx, tenant, req.Key); err != nil {
				return nil, nil, mapErr(err)
			}
			now = s.repo.DefaultFor(req.Key)
			return before, now, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return &TenantConfigResult{Data: &TenantConfigSet{
		Key:        req.Key,
		Value:      now,
		Overridden: false,
	}}, nil
}

// tenantAdmin is a tenant admin, as the audit caller, with the tenant the permission service scopes
// the request to.
func (s *Service) tenantAdmin(ctx context.Context) (kernel.Caller, uuid.UUID, error) {
	rc, err := s.checked(ctx, access.Admin)
	if err != nil {
		return kernel.Caller{}, uuid.Nil, err
	}
	tenant, err := s.scope.ScopedTenant(rc)
	if err != nil {
		return kernel.Caller{}, uuid.Nil, err
	}
	c, err := kernel.CallerOf(rc)
	return c, tenant, err
}

func (s *Service) checked(
	ctx context.Context,
	level access.Level,
) (*permission.RequestContext, error) {
	rc, err := kernel.Principal(ctx)
	if err != nil {
		return nil, err
	}
	if why := access.Refusal(level, rc); why != "" {
		return nil, kernel.Err(http.StatusForbidden, errcode.Forbidden, why)
	}
	return rc, nil
}
