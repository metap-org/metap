package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
)

// ActionCall is one invocation of an action declared in EntityDefinition.Actions.
type Call struct {
	Entity string
	Name   string
	// ID is the record an action with Scope "record" acts on; uuid.Nil for Scope "entity".
	ID    uuid.UUID
	Input Object
	RC    *permission.RequestContext
}

// ActionHandler runs one action. It is the handler type of the ActionRegistry. An application writes its
// actions with pkg/action (typed input and output, a context for records, audit and events, a step as one
// transaction), which registers them here; writing an ActionHandler directly still works, for what
// needs the raw call.
//
// A handler must read and write through a RecordBackend with call.RC, so
// the caller's own permissions bound what it can do. A business failure is a *ServiceError; any
// other error is internal.
type CallHandler func(ctx context.Context, call Call) (Object, error)

// ActionInvoker is what runs a declared action: an ActionRegistry in this process, or
// pkg/recordclient for another service's actions.
type Invoker interface {
	Invoke(ctx context.Context, call Call) (Object, error)
}

// ActionRegistry maps (entity, action name) to its handler. The zero value is not usable; use
// NewActionRegistry.
type Registry struct {
	mu       sync.RWMutex
	handlers map[string]CallHandler
}

func NewRegistry() *Registry {
	return &Registry{handlers: map[string]CallHandler{}}
}

func actionKey(entity, name string) string { return entity + "\x00" + name }

// Register adds a handler; registering the same (entity, name) twice is a programming error.
func (r *Registry) Register(entity, name string, h CallHandler) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := actionKey(entity, name)
	if _, dup := r.handlers[k]; dup {
		return fmt.Errorf("action %s.%s registered twice", entity, name)
	}
	r.handlers[k] = h
	return nil
}

// Invoke implements ActionInvoker. An unknown action is a 404.
func (r *Registry) Invoke(ctx context.Context, call Call) (Object, error) {
	r.mu.RLock()
	h, ok := r.handlers[actionKey(call.Entity, call.Name)]
	r.mu.RUnlock()
	if !ok {
		return nil, NewError(
			http.StatusNotFound,
			errcode.ActionNotFound,
			fmt.Sprintf("No action %q on entity %q.", call.Name, call.Entity),
		)
	}
	return h(ctx, call)
}

// Has reports whether a handler is registered.
func (r *Registry) Has(entity, name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.handlers[actionKey(entity, name)]
	return ok
}

// ToObject converts a handler's natural result (a map or struct) into the JSON object an action
// returns.
func ToObject(v any, err error) (Object, error) {
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var obj Object
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	return obj, nil
}
