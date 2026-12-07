package web

import (
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/web/internal/testhook"
)

// What a service's routes build their services from. Each is an interface, so a unit test puts an
// in-memory one in its place (package webtest) and needs no database.

// BaseRecords is the platform's own record service, without the service's guards (RecordBackend is
// the guarded one REST serves).
func (s *State) BaseRecords() action.Backend {
	if s.fakes != nil {
		return s.fakes.Records
	}
	return s.Crud
}

// Sink writes events and audit entries, and runs units of work.
func (s *State) Sink() action.Sink {
	if s.fakes != nil {
		return s.fakes.Sink
	}
	return action.NewSink(s.Router)
}

// Locks serialises work by key across every instance of the service.
func (s *State) Locks() action.Locker {
	if s.fakes != nil {
		return s.fakes.Locks
	}
	return s.Router
}

func init() {
	testhook.Install = func(state any, fakes testhook.Fakes) {
		s := state.(*State)
		s.fakes, s.Records = &fakes, fakes.Records
	}
}
