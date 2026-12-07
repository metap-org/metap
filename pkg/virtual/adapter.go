package virtual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

const defaultMaxLimit = 100

// Backend serves virtual entities as a crud.RecordBackend. It checks access, validates the
// request the way the Postgres planner does, then asks the entity's Repository.
type Backend struct {
	perms    ScopeResolver
	entities map[string]*Entity
	journal  Journal
}

var _ action.Backend = (*Backend)(nil)

// New builds a Backend over entities (each from Declare). Names must be unique.
func New(perms ScopeResolver, entities ...*Entity) (*Backend, error) {
	b := &Backend{
		perms:    perms,
		entities: map[string]*Entity{},
	}
	for _, e := range entities {
		if _, dup := b.entities[e.Def.Name]; dup {
			return nil, fmt.Errorf("virtual entity %q declared twice", e.Def.Name)
		}
		b.entities[e.Def.Name] = e
	}
	return b, nil
}

// WithJournal sets where audit entries and events of writes go (see Journal). Without one,
// writes still reach the store but leave no audit entry or event.
func (b *Backend) WithJournal(j Journal) *Backend {
	b.journal = j
	return b
}

// Handles reports whether name is a virtual entity of this backend.
func (b *Backend) Handles(name string) bool {
	_, ok := b.entities[name]
	return ok
}

func (b *Backend) entity(name string) (*Entity, error) {
	e, ok := b.entities[name]
	if !ok {
		return nil, action.NewError(http.StatusNotFound, errcode.EntityNotFound, "")
	}
	return e, nil
}

func (b *Backend) authorize(
	ctx context.Context,
	e *Entity,
	rc *permission.RequestContext,
	verb permission.EntityAction,
) (scope.Scope, error) {
	s, err := e.Access.authorize(ctx, b.perms, &e.Def, rc, verb)
	if err != nil {
		return scope.Scope{}, err
	}
	if err := s.Valid(); err != nil {
		return scope.Scope{}, err
	}
	return s, nil
}

func unsupported(what string) error {
	return action.NewError(
		http.StatusBadRequest,
		errcode.UnsupportedQuery,
		what+" is not supported by this entity's store",
	)
}

func (b *Backend) List(
	ctx context.Context,
	name string,
	in query.ListInput,
	rc *permission.RequestContext,
) (action.ListResult, error) {
	e, err := b.entity(name)
	if err != nil {
		return action.ListResult{}, err
	}
	s, err := b.authorize(ctx, e, rc, permission.ActionRead)
	if err != nil {
		return action.ListResult{}, err
	}
	q, err := planList(e, s, in)
	if err != nil {
		return action.ListResult{}, err
	}
	page, err := e.Repo.Find(ctx, q)
	if err != nil {
		return action.ListResult{}, err
	}
	out := action.ListResult{Data: make([]action.Record, 0, len(page.Records))}
	for _, r := range page.Records {
		out.Data = append(out.Data, toDto(e, r))
	}
	out.Page = action.PageInfo{
		Limit:      q.Limit,
		NextCursor: page.NextCursor,
		Offset:     q.Offset,
		Total:      page.Total,
	}
	return out, nil
}

func planList(e *Entity, s scope.Scope, in query.ListInput) (Query, error) {
	caps := e.Repo.Capabilities()
	if in.JQL != nil {
		return Query{}, unsupported("jql")
	}
	view, err := listViewOf(e.Def, in.ListView)
	if err != nil {
		return Query{}, err
	}
	maxLimit := int64(defaultMaxLimit)
	if view != nil {
		maxLimit = int64(view.MaxLimit)
	}
	limit := in.Limit
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	if err := checkPaging(in); err != nil {
		return Query{}, err
	}
	if err := checkFilters(view, in.Filters); err != nil {
		return Query{}, err
	}
	if err := checkCapabilities(caps, in); err != nil {
		return Query{}, err
	}
	return Query{
		Scope:     s,
		Filters:   in.Filters,
		Sort:      sortOf(e.Def, view, in.Sort),
		Limit:     limit,
		Cursor:    in.Cursor,
		Offset:    in.Offset,
		Search:    in.Search,
		WithTotal: in.WithTotal,
	}, nil
}

func (b *Backend) Get(
	ctx context.Context,
	name string,
	id uuid.UUID,
	rc *permission.RequestContext,
) (action.GetResult, error) {
	e, err := b.entity(name)
	if err != nil {
		return action.GetResult{}, err
	}
	s, err := b.authorize(ctx, e, rc, permission.ActionRead)
	if err != nil {
		return action.GetResult{}, err
	}
	r, err := e.Repo.FindOne(ctx, s, id)
	if err != nil {
		return action.GetResult{}, mapStoreError(err)
	}
	return action.GetResult{
		Record: toDto(e, r),
		Capabilities: action.RecordCapabilities{
			WritableFields: []string{},
			Transitions:    []action.TransitionAvailability{},
		},
	}, nil
}

func (b *Backend) GetMany(
	ctx context.Context,
	name string,
	ids []uuid.UUID,
	rc *permission.RequestContext,
) ([]action.GetManyResult, error) {
	e, err := b.entity(name)
	if err != nil {
		return nil, err
	}
	s, err := b.authorize(ctx, e, rc, permission.ActionRead)
	if err != nil {
		return nil, err
	}
	out := make([]action.GetManyResult, 0, len(ids))
	for _, id := range ids {
		r, err := e.Repo.FindOne(ctx, s, id)
		if errors.Is(err, ErrNotFound) {
			continue // absent, as CrudService does for an id it will not show
		}
		if err != nil {
			return nil, mapStoreError(err)
		}
		out = append(out, action.GetManyResult{
			ID:     id,
			Record: toDto(e, r),
			Capabilities: action.RecordCapabilities{
				WritableFields: []string{},
				Transitions:    []action.TransitionAvailability{},
			},
		})
	}
	return out, nil
}

func (b *Backend) Aggregate(
	ctx context.Context,
	name string,
	spec query.AggregateSpec,
	rc *permission.RequestContext,
) ([]json.RawMessage, error) {
	e, err := b.entity(name)
	if err != nil {
		return nil, err
	}
	s, err := b.authorize(ctx, e, rc, permission.ActionRead)
	if err != nil {
		return nil, err
	}
	if !e.Repo.Capabilities().Aggregate {
		return nil, unsupported("aggregate")
	}
	input, err := spec.IntoInput()
	if err != nil {
		return nil, action.NewError(http.StatusBadRequest, errcode.InvalidAggregate, err.Error())
	}
	// Like PlanAggregate, the filters allowed are the union of every list view's.
	allowed := map[string]bool{}
	for _, v := range e.Def.ListViews {
		for _, f := range v.Filters {
			allowed[f] = true
		}
	}
	for _, kv := range input.Filters {
		if !allowed[kv[0]] {
			return nil, action.BadRequest("").
				WithFields(map[string][]string{kv[0]: {"not a filter of this entity"}})
		}
	}
	return e.Repo.Aggregate(ctx, AggQuery{
		Scope: s,
		Spec:  spec,
		Input: input,
	})
}

func mapStoreError(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return action.NotFound("")
	case errors.Is(err, ErrVersionConflict):
		return action.NewError(http.StatusConflict, errcode.VersionConflict, "")
	}
	return err
}

func toDto(e *Entity, r Record) action.Record {
	data := make(action.Object, len(r.Data))
	for k, v := range r.Data {
		raw, err := json.Marshal(v)
		if err != nil {
			continue // a value that does not marshal is left out rather than failing the read
		}
		data[k] = raw
	}
	return action.Record{
		ID:        r.ID,
		Entity:    e.Def.Name,
		Data:      data,
		Version:   r.Version,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
	}
}

// listViewOf is the named list view, or the first one when none is named.
func listViewOf(def metadata.EntityDefinition, name *string) (*metadata.EntityListView, error) {
	if name == nil {
		if len(def.ListViews) == 0 {
			return nil, nil
		}
		return &def.ListViews[0], nil
	}
	for i := range def.ListViews {
		if def.ListViews[i].Name == *name {
			return &def.ListViews[i], nil
		}
	}
	return nil, action.BadRequest("").
		WithFields(map[string][]string{"listView": {"unknown list view"}})
}

func checkPaging(in query.ListInput) error {
	invalid := func(message string) error {
		return action.NewError(http.StatusBadRequest, errcode.InvalidOffset, message)
	}
	if in.Offset < 0 || in.Offset > query.MaxListOffset {
		return invalid(fmt.Sprintf("`offset` must be between 0 and %d.", query.MaxListOffset))
	}
	if in.Offset > 0 && in.Cursor != nil {
		return invalid("`offset` and `cursor` cannot be combined.")
	}
	return nil
}

func checkFilters(view *metadata.EntityListView, filters [][2]string) error {
	var allowed []string
	if view != nil {
		allowed = view.Filters
	}
	for _, kv := range filters {
		if !slices.Contains(allowed, kv[0]) {
			return action.BadRequest("").
				WithFields(map[string][]string{kv[0]: {"not a filter of this list"}})
		}
	}
	return nil
}

// checkCapabilities refuses what the store behind the entity cannot do.
func checkCapabilities(caps Capabilities, in query.ListInput) error {
	switch {
	case in.Search != nil && !caps.Search:
		return unsupported("search")
	case in.Offset > 0 && !caps.Offset:
		return unsupported("offset")
	case in.Cursor != nil && !caps.Cursor:
		return unsupported("cursor")
	case in.WithTotal && !caps.Total:
		return unsupported("total")
	}
	return nil
}

// sortOf is the asked sort when the field can be sorted on, else the view's default.
func sortOf(def metadata.EntityDefinition, view *metadata.EntityListView, asked *string) *string {
	if asked != nil && sortable(def, *asked) {
		return asked
	}
	if view != nil {
		return view.DefaultSort
	}
	return nil
}

func sortable(def metadata.EntityDefinition, name string) bool {
	if name == "createdAt" || name == "updatedAt" {
		return true
	}
	return slices.ContainsFunc(def.Fields, func(f metadata.EntityField) bool {
		return f.Name == name && f.Sortable != nil && *f.Sortable
	})
}
