//go:build !linux

package db

import (
	"syscall"
	"time"
)

// limitSilence leaves it to the keepalive of idle connections.
func limitSilence(syscall.RawConn, time.Duration) error { return nil }
