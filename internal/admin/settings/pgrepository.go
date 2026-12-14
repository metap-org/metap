package settings

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/tenancy"
)

// EffectiveConfigFunc is the cache-first read of a tenant's effective configuration.
type EffectiveConfigFunc func(ctx context.Context, tenant uuid.UUID) *config.EffectiveConfig

// PgSettingRepository adapts config.Store: a tenant's overrides live in its own database.
type PgSettingRepository struct {
	store     *config.Store
	router    *tenancy.Router
	effective EffectiveConfigFunc
}

// PgSettingRepository is checked against the interface at compile time.
var _ SettingRepository = (*PgSettingRepository)(nil)

func NewPgSettingRepository(
	store *config.Store,
	router *tenancy.Router,
	effective EffectiveConfigFunc,
) *PgSettingRepository {
	return &PgSettingRepository{
		store:     store,
		router:    router,
		effective: effective,
	}
}

func (s *PgSettingRepository) TenantView(ctx context.Context, tenant uuid.UUID) []TenantEntry {
	view := s.effective(ctx, tenant).TenantView()
	out := make([]TenantEntry, len(view))
	for i, e := range view {
		out[i] = TenantEntry{
			Def:        e.Def,
			Value:      e.Value,
			Overridden: e.Overridden,
		}
	}
	return out
}

func (s *PgSettingRepository) TenantValue(
	ctx context.Context,
	tenant uuid.UUID,
	key string,
) json.RawMessage {
	if config.Lookup(key) == nil {
		return nil
	}
	return s.effective(ctx, tenant).Get(key)
}

func (s *PgSettingRepository) SetTenant(
	ctx context.Context,
	tenant uuid.UUID,
	key string,
	value json.RawMessage,
) error {
	tx, err := s.router.Begin(ctx, tenant)
	if err != nil {
		return err
	}
	if err := s.store.SetTenant(ctx, tx, tenant, key, value); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func (s *PgSettingRepository) ResetTenant(ctx context.Context, tenant uuid.UUID, key string) error {
	tx, err := s.router.Begin(ctx, tenant)
	if err != nil {
		return err
	}
	if err := s.store.ResetTenant(ctx, tx, tenant, key); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

// DefaultFor is the declared default: the tenant cache drops its copy only when the change commits, so
// asking it here would still show the override.
func (s *PgSettingRepository) DefaultFor(key string) json.RawMessage {
	if config.Lookup(key) == nil {
		return nil
	}
	return s.store.Current().Get(key)
}
