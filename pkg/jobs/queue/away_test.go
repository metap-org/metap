package queue

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

type answer int

func (a answer) Error() string       { return http.StatusText(int(a)) }
func (a answer) HTTPStatusCode() int { return int(a) }

func TestOnlyWhatIsAwayWaits(t *testing.T) {
	refused := httptest.NewServer(nil)
	refused.Close()
	_, noServer := http.Get(refused.URL) //nolint:noctx,bodyclose // It fails.
	require.Error(t, noServer)
	_, noDatabase := pgx.Connect(
		t.Context(),
		"postgres://a:b@"+refused.Listener.Addr().String()+"/c",
	)
	require.Error(t, noDatabase)

	silent, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // A test.
	require.NoError(t, err)
	defer silent.Close()
	short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(
		short,
		http.MethodGet,
		"http://"+silent.Addr().String(),
		nil,
	)
	require.NoError(t, err)
	_, slow := http.DefaultClient.Do(request) //nolint:bodyclose // It fails.
	require.Error(t, slow)

	for name, one := range map[string]struct {
		err  error
		away bool
	}{
		"no server":       {noServer, true},
		"no database":     {noDatabase, true},
		"a pooler's word": {&pgconn.PgError{Code: "08P01"}, true},
		"it stops":        {&pgconn.PgError{Code: "57P01"}, true},
		"a broken rule":   {&pgconn.PgError{Code: "23505"}, false},
		"answer 503":      {answer(503), true},
		"answer 404":      {answer(404), false},
		"a time limit":    {slow, false},
		"anything else":   {errors.New("no such picture"), false},
	} {
		marked := WaitIfAway(fmt.Errorf("working: %w", one.err))
		_, away := errors.AsType[awayError](marked)
		require.Equal(t, one.away, away, name)
		require.ErrorIs(t, marked, one.err, name)
	}
	require.NoError(t, WaitIfAway(nil))
}
