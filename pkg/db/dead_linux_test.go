package db

import (
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestLeaveDead(t *testing.T) {
	server, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer server.Close() //nolint:errcheck // Only for this test.

	for given, want := range map[string]time.Duration{"": silence, "&connect_timeout=3": 3 * time.Second} {
		config, err := pgxpool.ParseConfig(
			"postgres://a@" + server.Addr().String() + "/a?sslmode=disable" + given,
		)
		require.NoError(t, err)
		LeaveDead(&config.ConnConfig.Config)
		require.Equal(t, want, config.ConnConfig.ConnectTimeout)

		conn, err := config.ConnConfig.DialFunc(t.Context(), "tcp", server.Addr().String())
		require.NoError(t, err)
		defer conn.Close() //nolint:errcheck // Only for this test.
		raw, err := conn.(*net.TCPConn).SyscallConn()
		require.NoError(t, err)
		require.NoError(t, raw.Control(func(fd uintptr) {
			for option, want := range map[int]int{
				userTimeout: 10_000, syscall.TCP_KEEPIDLE: 10, syscall.TCP_KEEPINTVL: 5, syscall.TCP_KEEPCNT: 2,
			} {
				got, err := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, option)
				require.NoError(t, err)
				require.Equal(t, want, got, option)
			}
		}))
	}
}

// Tests and tools reach a server on the same machine by a file.
func TestLeaveDeadThroughAFile(t *testing.T) {
	path := t.TempDir() + "/socket"
	server, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer server.Close() //nolint:errcheck // Only for this test.
	config, err := pgxpool.ParseConfig("postgres://a@localhost/a")
	require.NoError(t, err)
	LeaveDead(&config.ConnConfig.Config)
	conn, err := config.ConnConfig.DialFunc(t.Context(), "unix", path)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}
