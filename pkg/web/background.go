package web

import "log/slog"

// maxBackground is how many background tasks may run at once. A task here is work a response must
// not wait for (an email, a cleanup), so a burst of requests must not become a burst of goroutines.
const maxBackground = 32

var backgroundSlots = make(chan struct{}, maxBackground)

// goBackground runs fn in its own goroutine and reports whether it started. The Recover
// middleware only covers the goroutine of the request, so without this a panic in fn would end
// the process. A panic is logged and the slot freed. When every slot is taken fn does not run
// (false): the caller answers as it would have, and the work is dropped under load rather than
// queued without bound.
func goBackground(task string, fn func()) bool {
	select {
	case backgroundSlots <- struct{}{}:
	default:
		slog.Warn("background task dropped: too many running", "task", task)
		return false
	}
	go func() {
		defer func() {
			<-backgroundSlots
			if r := recover(); r != nil {
				slog.Error("background task panicked", "task", task, "panic", r)
			}
		}()
		fn()
	}()
	return true
}
