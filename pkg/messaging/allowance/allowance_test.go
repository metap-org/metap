package allowance_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/messaging/allowance"
)

func TestOnlyAConnectionThatWasNotMadeIsAway(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // A test.
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	var dialer net.Dialer
	_, refused := dialer.DialContext(t.Context(), "tcp", closed.Addr().String())
	require.Error(t, refused)
	over, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, late := dialer.DialContext(over, "tcp", closed.Addr().String())
	require.Error(t, late)

	for name, err := range map[string]error{"refused": refused, "late": late} {
		away, ok := allowance.AwayFrom(fmt.Errorf("sending: %w", err))
		require.True(t, ok, name)
		require.NotErrorIs(t, away, context.DeadlineExceeded, name)
		_, network := errors.AsType[net.Error](error(away))
		require.True(t, network, name)
	}
	for name, err := range map[string]error{
		"said no": errors.New("550 no mailbox here"),
		"cut off": &net.OpError{Op: "read", Err: errors.New("connection reset by peer")},
	} {
		_, ok := allowance.AwayFrom(err)
		require.False(t, ok, name)
	}
}
