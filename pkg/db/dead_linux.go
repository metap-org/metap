package db

import (
	"syscall"
	"time"
)

// userTimeout is TCP_USER_TIMEOUT, which syscall does not name.
const userTimeout = 0x12

func limitSilence(socket syscall.RawConn, limit time.Duration) error {
	var failed error
	if err := socket.Control(func(fd uintptr) {
		failed = syscall.SetsockoptInt(
			int(fd),
			syscall.IPPROTO_TCP,
			userTimeout,
			int(limit.Milliseconds()),
		)
	}); err != nil {
		return err
	}
	return failed
}
