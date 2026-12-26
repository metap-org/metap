package db

import (
	"net"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// silence is how long a server may leave what we sent without a receipt. The kernel of the other machine sends it, so a slow
// statement or a busy server does not count. It is also the time for a new connection without connect_timeout in its address.
const silence = 10 * time.Second

// LeaveDead closes connections to a machine that is gone. A server that stops says so. One that lost its power or its
// network says nothing, and by default a connection to it lasts for minutes: each request that gets it from the pool waits
// until its own time is over, although a standby has long taken over. For whoever opens a pool without Connect.
func LeaveDead(config *pgconn.Config) {
	// This is what pgconn sets when the address says nothing.
	if config.ConnectTimeout == 0 || config.ConnectTimeout == 2*time.Minute {
		config.ConnectTimeout = silence
	}
	config.DialFunc = (&net.Dialer{
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: silence, Interval: silence / 2, Count: 2},
		Control: func(network, _ string, socket syscall.RawConn) error {
			if network == "unix" {
				return nil
			}
			return limitSilence(socket, silence)
		},
	}).DialContext
}
