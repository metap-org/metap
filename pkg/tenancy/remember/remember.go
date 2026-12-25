// Package remember keeps the answers of a question that comes with every request and goes to a database or to
// another service, and can go on with the last answer while that cannot be reached.
package remember

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/metap-org/metap/pkg/kit/standard"
)

const (
	// askAgain is how long an old answer is used before the next try, while the source is away.
	askAgain = 5 * time.Second
	// purgeFrom is the number of answers from which old ones are looked for and dropped.
	purgeFrom = 4096
)

// Answers remembers answers by key. Set the fields before the first Get.
type Answers[V any] struct {
	// TTL is how long an answer counts without asking again.
	TTL time.Duration
	// Stale is for how much longer an answer that Keep accepts is used when asking fails. 0 = the failure
	// is what Get returns.
	Stale time.Duration
	Keep  func(V) bool
	// Timeout bounds one question, which then also goes on when the caller that caused it leaves. 0 = the
	// question ends with its caller.
	Timeout time.Duration
	// Max is the most answers held, for keys that anybody can make up. 0 = no limit.
	Max int
	// Now is time.Now if nil.
	Now func() time.Time

	mu    sync.Mutex
	known map[string]answer[V]
	purge int
	// asking lets callers that miss the same key wait for one question.
	asking singleflight.Group
}

type answer[V any] struct {
	value V
	// fresh is until when the answer counts, end until when it may be used while the source is away.
	fresh, end time.Time
	// away: the last question failed.
	away bool
}

// Get is the answer for key, from ask when none is remembered.
//
// The first caller after the source went away waits for the failure. Later ones get the old answer at once,
// and a question in the background finds out when the source is back.
func (a *Answers[V]) Get(
	ctx context.Context,
	key string,
	ask func(context.Context) (V, error),
) (V, error) {
	now := a.now()
	a.mu.Lock()
	got, ok := a.known[key]
	a.mu.Unlock()
	if ok && now.Before(got.fresh) {
		return got.value, nil
	}
	if ok && got.away && now.Before(got.end) {
		a.asking.DoChan(key, func() (any, error) {
			return a.refresh(context.WithoutCancel(ctx), key, ask)
		})
		return got.value, nil
	}
	v, err, _ := a.asking.Do(key, func() (any, error) { return a.refresh(ctx, key, ask) })
	if err != nil {
		var none V
		return none, err
	}
	return v.(V), nil
}

func (a *Answers[V]) refresh(
	ctx context.Context,
	key string,
	ask func(context.Context) (V, error),
) (V, error) {
	// Somebody else may have asked while this caller waited for its turn.
	a.mu.Lock()
	got, ok := a.known[key]
	a.mu.Unlock()
	if ok && a.now().Before(got.fresh) {
		return got.value, nil
	}
	if a.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), a.Timeout)
		defer cancel()
	}
	value, err := ask(ctx)
	now := a.now()
	if err != nil {
		if !ok || !now.Before(got.end) || a.Stale <= 0 {
			var none V
			return none, err
		}
		if !got.away {
			slog.WarnContext(
				ctx,
				"going on with the last known answer",
				"key",
				key,
				"until",
				got.end,
				standard.LogError,
				err,
			)
		}
		got.away, got.fresh = true, now.Add(askAgain)
		if got.fresh.After(got.end) {
			got.fresh = got.end
		}
		a.put(key, got, now)
		return got.value, nil
	}
	next := answer[V]{
		value: value,
		fresh: now.Add(a.TTL),
		end:   now.Add(a.TTL),
	}
	if a.Stale > 0 && (a.Keep == nil || a.Keep(value)) {
		next.end = next.end.Add(a.Stale)
	}
	a.put(key, next, now)
	return value, nil
}

func (a *Answers[V]) put(key string, value answer[V], now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.known == nil {
		a.known, a.purge = map[string]answer[V]{}, purgeFrom
	}
	if a.Max > 0 {
		a.purge = min(a.purge, a.Max)
	}
	if len(a.known) >= a.purge {
		for k, v := range a.known {
			if !now.Before(v.end) {
				delete(a.known, k)
			}
		}
		if a.Max > 0 && len(a.known) >= a.Max {
			clear(a.known)
		}
		a.purge = max(purgeFrom, 2*len(a.known))
	}
	a.known[key] = value
}

// Forget drops the answer for key, for a caller who knows that it changed.
func (a *Answers[V]) Forget(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.known, key)
}

// Len is the number of answers held.
func (a *Answers[V]) Len() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.known)
}

func (a *Answers[V]) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}
