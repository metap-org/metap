package queue

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

type awayError struct{ error }

func (e awayError) Unwrap() error { return e.error }

// WaitIfAway marks an error of a job which says that a service of ours could not be reached: a database, the
// storage. The job then waits and runs again, and that is no attempt, until it is a day old. All other errors stay
// as they are, also a time limit, as the job itself may be what takes so long.
//
// It is for handlers whose work must not be lost to an outage. Do not use it for the server of somebody else, which
// may never come back.
func WaitIfAway(err error) error {
	if err == nil || !unreachable(err) {
		return err
	}
	return awayError{err}
}

func unreachable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	if refused, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch refused.Code {
		// It stops, starts, or has no connection left.
		case "57P01", "57P02", "57P03", "53300":
			return true
		}
		// This class is for connections. PgBouncer uses it too.
		return strings.HasPrefix(refused.Code, "08")
	}
	// As the clients of S3 have it.
	var answered interface {
		error
		HTTPStatusCode() int
	}
	if errors.As(err, &answered) && answered.HTTPStatusCode() > 0 {
		return answered.HTTPStatusCode() >= http.StatusInternalServerError
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); ok {
		return true
	}
	_, network := errors.AsType[net.Error](err)
	return network || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrUnexpectedEOF)
}
