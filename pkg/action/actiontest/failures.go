package actiontest

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/metap-org/metap/pkg/action"
)

// ErrDown is the failure the helpers below inject: what a service sees when its database is down.
var ErrDown = errors.New("actiontest: database is down")

// FailReads makes every read of one kind ("get" or "list") of entity fail with ErrDown.
func (r *Records) FailReads(op, entity string) {
	r.FailRead = func(o, e string) error {
		if o == op && e == entity {
			return ErrDown
		}
		return nil
	}
}

// FailWrites makes every write of entity fail with ErrDown.
func (r *Records) FailWrites(entity string) {
	r.FailWrite = func(w Write) error {
		if w.Entity == entity {
			return ErrDown
		}
		return nil
	}
}

// Log is the writes made so far, as "op entity".
func (r *Records) Log() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, w := range r.Writes {
		out = append(out, w.Op+" "+w.Entity)
	}
	return out
}

// Written is the data of the last write to entity, decoded; nil when there was none.
func (r *Records) Written(entity string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.Writes) - 1; i >= 0; i-- {
		if w := r.Writes[i]; w.Entity == entity {
			out := map[string]any{}
			for field, raw := range w.Data {
				var v any
				_ = json.Unmarshal(raw, &v)
				out[field] = v
			}
			return out
		}
	}
	return nil
}

// Status is the HTTP status err would be answered with: 200 for nil, 500 for anything that is not
// an action.Error.
func Status(err error) int {
	if err == nil {
		return 200
	}
	if se, ok := action.AsError(err); ok {
		return int(se.Status)
	}
	return 500
}

// FailNth makes the n-th read or write from now on fail with ErrDown, and returns whether it was
// reached. Looping n upwards until it is not breaks every step of an action in turn:
//
//	for n, reached := 1, true; reached; n++ {
//		records := seed()
//		hit := records.FailNth(n)
//		err := service.Do(ctx)
//		reached = hit()
//		// assert: done completely, or err and nothing changed
//	}
func (r *Records) FailNth(n int) (reached func() bool) {
	var mu sync.Mutex
	calls := 0
	next := func() error {
		mu.Lock()
		defer mu.Unlock()
		if calls++; calls == n {
			return ErrDown
		}
		return nil
	}
	r.FailRead = func(string, string) error { return next() }
	r.FailWrite = func(Write) error { return next() }
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls >= n
	}
}
