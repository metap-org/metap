package remember

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errAway = errors.New("away")

type source struct {
	mu    sync.Mutex
	value string
	err   error
	slow  time.Duration
	asked int
}

func (s *source) set(value string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value, s.err = value, err
}

func (s *source) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

func (s *source) ask(ctx context.Context) (string, error) {
	s.mu.Lock()
	s.asked++
	value, err, slow := s.value, s.err, s.slow
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(slow):
		return value, err
	}
}

func TestAnAnswerCountsForItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &source{value: "one"}
		a := &Answers[string]{TTL: 30 * time.Second}
		get := func() (string, error) { return a.Get(t.Context(), "k", s.ask) }
		for range 3 {
			got, err := get()
			require.NoError(t, err)
			assert.Equal(t, "one", got)
		}
		assert.Equal(t, 1, s.count())

		// Without Stale a source that is away fails the caller, as soon as the answer is too old.
		s.set("", errAway)
		time.Sleep(30 * time.Second)
		_, err := get()
		require.ErrorIs(t, err, errAway)
		s.set("two", nil)
		got, err := get()
		require.NoError(t, err)
		assert.Equal(t, "two", got)
	})
}

func TestTheLastAnswerIsUsedWhileTheSourceIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &source{value: "one"}
		a := &Answers[string]{
			TTL:     30 * time.Second,
			Stale:   15 * time.Minute,
			Timeout: 2 * time.Second,
		}
		get := func() (string, error) { return a.Get(t.Context(), "k", s.ask) }
		_, err := get()
		require.NoError(t, err)

		// The source hangs. The first caller waits for the timeout, and nobody after it does.
		s.slow = time.Hour
		time.Sleep(31 * time.Second)
		began := time.Now()
		got, err := get()
		require.NoError(t, err)
		assert.Equal(t, "one", got)
		assert.Equal(t, 2*time.Second, time.Since(began))
		for range 10 * 60 {
			time.Sleep(time.Second)
			began = time.Now()
			got, err = get()
			require.NoError(t, err)
			assert.Equal(t, "one", got)
			assert.Zero(t, time.Since(began))
		}
		assert.Less(t, s.count(), 150, "a source that is away is not asked by every caller")

		// It is back, and changed.
		s.mu.Lock()
		s.slow, s.value = 0, "two"
		s.mu.Unlock()
		for range 10 {
			time.Sleep(time.Second)
			got, err = get()
			require.NoError(t, err)
		}
		assert.Equal(t, "two", got)

		// It is away for too long.
		s.set("", errAway)
		for range 14 * 60 {
			time.Sleep(time.Second)
			_, err = get()
			require.NoError(t, err)
		}
		time.Sleep(2 * time.Minute)
		_, err = get()
		require.ErrorIs(t, err, errAway)
		synctest.Wait()
	})
}

func TestOnlyWhatKeepAcceptsOutlivesItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &source{value: "no"}
		a := &Answers[string]{
			TTL:   time.Second,
			Stale: time.Hour,
			Keep:  func(v string) bool { return v != "no" },
		}
		_, err := a.Get(t.Context(), "k", s.ask)
		require.NoError(t, err)
		s.set("", errAway)
		time.Sleep(time.Second)
		_, err = a.Get(t.Context(), "k", s.ask)
		require.ErrorIs(t, err, errAway)
	})
}

func TestACallerThatLeavesDoesNotSpoilTheAnswerOfOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &source{value: "one", slow: time.Second}
		a := &Answers[string]{TTL: time.Minute, Timeout: 2 * time.Second}
		leaving, leave := context.WithTimeout(t.Context(), time.Millisecond)
		defer leave()
		go func() { _, _ = a.Get(leaving, "k", s.ask) }()
		time.Sleep(500 * time.Millisecond)
		got, err := a.Get(t.Context(), "k", s.ask)
		require.NoError(t, err)
		assert.Equal(t, "one", got)
		assert.Equal(t, 1, s.count())
	})
}

func TestOldAnswersDoNotPileUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &source{value: "one"}
		for name, a := range map[string]*Answers[string]{
			"time":  {TTL: time.Second},
			"limit": {TTL: time.Hour, Max: 4096},
		} {
			for i := range 5 * purgeFrom {
				_, err := a.Get(t.Context(), fmt.Sprint(i), s.ask)
				require.NoError(t, err)
				if i%1000 == 0 {
					time.Sleep(time.Second)
				}
			}
			assert.LessOrEqual(t, a.Len(), 2*purgeFrom, name)
			if a.Max > 0 {
				assert.LessOrEqual(t, a.Len(), a.Max)
			}
		}
	})
}
