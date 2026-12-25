package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

// RouteBackends is a RecordBackend that sends each call for an entity in byEntity to that
// entity's backend and everything else to fallback — how a service serves an entity whose records
// live outside its own database (a read model over another system) next to its own.
func RouteBackends(fallback Backend, byEntity map[string]Backend) Backend {
	if len(byEntity) == 0 {
		return fallback
	}
	return &routedBackend{
		fallback: fallback,
		byEntity: byEntity,
	}
}

type routedBackend struct {
	fallback Backend
	byEntity map[string]Backend
}

func (b *routedBackend) forEntity(entity string) Backend {
	if be, ok := b.byEntity[entity]; ok {
		return be
	}
	return b.fallback
}

func (b *routedBackend) List(
	ctx context.Context,
	entity string,
	input query.ListInput,
	rc *permission.RequestContext,
) (ListResult, error) {
	return b.forEntity(entity).List(ctx, entity, input, rc)
}

func (b *routedBackend) Get(
	ctx context.Context,
	entity string,
	id uuid.UUID,
	rc *permission.RequestContext,
) (GetResult, error) {
	return b.forEntity(entity).Get(ctx, entity, id, rc)
}

func (b *routedBackend) GetMany(
	ctx context.Context,
	entity string,
	ids []uuid.UUID,
	rc *permission.RequestContext,
) ([]GetManyResult, error) {
	return b.forEntity(entity).GetMany(ctx, entity, ids, rc)
}

func (b *routedBackend) Create(
	ctx context.Context,
	entity string,
	data Object,
	rc *permission.RequestContext,
	reason *string,
) (Record, error) {
	return b.forEntity(entity).Create(ctx, entity, data, rc, reason)
}

func (b *routedBackend) Update(
	ctx context.Context,
	entity string,
	id uuid.UUID,
	expectedVersion int32,
	data Object,
	rc *permission.RequestContext,
	reason *string,
) (Record, error) {
	return b.forEntity(entity).Update(ctx, entity, id, expectedVersion, data, rc, reason)
}

func (b *routedBackend) Transition(
	ctx context.Context,
	entity string,
	id uuid.UUID,
	move Move,
	data Object,
	rc *permission.RequestContext,
	reason *string,
) (Record, error) {
	action, expectedVersion := move.Action, move.ExpectedVersion
	return b.forEntity(entity).
		Transition(ctx, entity, id, Move{
			Action:          action,
			ExpectedVersion: expectedVersion,
		}, data, rc, reason)
}

func (b *routedBackend) Delete(
	ctx context.Context,
	entity string,
	id uuid.UUID,
	expectedVersion int32,
	rc *permission.RequestContext,
	reason *string,
) (Record, error) {
	return b.forEntity(entity).Delete(ctx, entity, id, expectedVersion, rc, reason)
}

func (b *routedBackend) Aggregate(
	ctx context.Context,
	entity string,
	spec query.AggregateSpec,
	rc *permission.RequestContext,
) ([]json.RawMessage, error) {
	return b.forEntity(entity).Aggregate(ctx, entity, spec, rc)
}

// CreateAll implements Creator when one backend has all of the entities, as nothing else can write all or nothing.
func (b *routedBackend) CreateAll(
	ctx context.Context,
	records []New,
	rc *permission.RequestContext,
	reason *string,
) error {
	if len(records) == 0 {
		return nil
	}
	first, err := b.forAll(records, nil)
	if err != nil {
		return err
	}
	creator, ok := first.(Creator)
	if !ok {
		return fmt.Errorf(
			"action: the backend of %s cannot create several records at once",
			records[0].Entity,
		)
	}
	return creator.CreateAll(ctx, records, rc, reason)
}

// ChangeAll implements Changer as CreateAll implements Creator.
func (b *routedBackend) ChangeAll(
	ctx context.Context,
	made []New,
	changed []Change,
	rc *permission.RequestContext,
	reason *string,
) error {
	if len(made)+len(changed) == 0 {
		return nil
	}
	first, err := b.forAll(made, changed)
	if err != nil {
		return err
	}
	changer, ok := first.(Changer)
	if !ok {
		return errors.New("action: the backend of these records cannot change several at once")
	}
	return changer.ChangeAll(ctx, made, changed, rc, reason)
}

func (b *routedBackend) forAll(made []New, changed []Change) (Backend, error) {
	entities := make([]string, 0, len(made)+len(changed))
	for _, r := range made {
		entities = append(entities, r.Entity)
	}
	for _, r := range changed {
		entities = append(entities, r.Entity)
	}
	first := b.forEntity(entities[0])
	for _, entity := range entities[1:] {
		if b.forEntity(entity) != first {
			return nil, fmt.Errorf(
				"action: %s and %s are not in one place, so they cannot be written together",
				entities[0],
				entity,
			)
		}
	}
	return first, nil
}
