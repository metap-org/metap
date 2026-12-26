package httpx_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/metap-org/metap/pkg/kit/httpx"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func TestWhatTheClusterAsksHasAPortOfItsOwn(t *testing.T) {
	service, internal := freePort(t), freePort(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	go func() {
		ended <- httpx.ServeApart(ctx, httpx.NewServer(fmt.Sprintf("127.0.0.1:%d", service), handler), internal, time.Second)
	}()
	ask := func(port int, path string) int {
		for range 100 {
			answer, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
			if err == nil {
				_ = answer.Body.Close()
				return answer.StatusCode
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("nobody listens on %d", port)
		return 0
	}
	for path, want := range map[string][2]int{
		"/health": {404, 200}, "/ready": {404, 200}, "/metrics": {404, 200},
		"//metrics": {404, 200}, "/x/../metrics": {404, 200}, "/metrics/": {404, 200},
		"/api/orders": {200, 404}, "/": {200, 404},
	} {
		if got := [2]int{ask(service, path), ask(internal, path)}; got != want {
			t.Errorf("%s answers %v on the two ports, want %v", path, got, want)
		}
	}
	stop()
	if err := <-ended; err != nil {
		t.Errorf("it ended with %v", err)
	}
}

func TestAnInternalPortThatIsTakenEndsTheService(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	for name, port := range map[string]int{"taken": taken.Addr().(*net.TCPAddr).Port, "the same": 0} {
		service := freePort(t)
		if port == 0 {
			port = service
		}
		err := httpx.ServeApart(
			t.Context(),
			httpx.NewServer(
				fmt.Sprintf("127.0.0.1:%d", service),
				http.NotFoundHandler(),
			),
			port,
			time.Second,
		)
		if err == nil {
			t.Errorf("%s: it goes on without the port", name)
		}
	}
}
