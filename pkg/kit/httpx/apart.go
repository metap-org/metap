package httpx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"time"
)

// forCluster are the paths that a cluster asks, and nobody else should.
var forCluster = []string{"/health", "/ready", "/metrics"}

// ServeApart is ServeContext, with /health, /ready and /metrics on a port of their own and nothing else there. The port of
// server answers 404 to them then, so that no wrong route shows them to the public. With internalPort 0 all stays on one port.
func ServeApart(
	ctx context.Context,
	server *http.Server,
	internalPort int,
	shutdownTimeout time.Duration,
) error {
	if internalPort == 0 {
		return ServeContext(ctx, server, shutdownTimeout)
	}
	host, port, err := net.SplitHostPort(server.Addr)
	if err != nil {
		return fmt.Errorf("the address of the server: %w", err)
	}
	if port == strconv.Itoa(internalPort) {
		return errors.New("the internal port is that of the service itself")
	}
	all := server.Handler
	server.Handler = only(all, false)
	internal := NewServer(net.JoinHostPort(host, strconv.Itoa(internalPort)), only(all, true))

	// One that ends takes the other with it.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		defer stop()
		ended <- ServeContext(ctx, internal, shutdownTimeout)
	}()
	err = ServeContext(ctx, server, shutdownTimeout)
	stop()
	return errors.Join(err, <-ended)
}

// only passes on what is for the cluster, or what is not.
func only(next http.Handler, cluster bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.Contains(forCluster, path.Clean("/"+r.URL.Path)) != cluster {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
