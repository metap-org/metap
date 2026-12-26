// Package logs sets up slog so that each line says which request, tenant and job it belongs to. Whoever knows such a
// thing puts it into the context once (With), and every line that is written with that context has it:
//
//	slog.ErrorContext(ctx, "the storage did not answer", standard.LogError, err)
//
// httpx, tenantctx and the job queue already do that for request_id, trace_id, tenant_id and job.
package logs

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/metap-org/metap/pkg/kit/env"
)

type key struct{}

// known is what a context says about its lines. It is never changed, only replaced.
type known struct {
	fields []slog.Attr
	told   *collected
}

// collected hears of the fields that are found later, further down.
type collected struct {
	mu     sync.Mutex
	fields []slog.Attr
	// around is who collects further up.
	around *collected
}

// With returns ctx with fields for each line that is written with it. A field with the key of an older one replaces it, and
// an empty text removes it.
func With(ctx context.Context, fields ...slog.Attr) context.Context {
	before, _ := ctx.Value(key{}).(known)
	now := known{fields: merge(before.fields, fields), told: before.told}
	for told := now.told; told != nil; told = told.around {
		told.mu.Lock()
		told.fields = merge(told.fields, fields)
		told.mu.Unlock()
	}
	return context.WithValue(ctx, key{}, now)
}

// Fields are those of ctx. The caller must not change them.
func Fields(ctx context.Context) []slog.Attr {
	k, _ := ctx.Value(key{}).(known)
	return k.fields
}

// Collect is for a line about something that others look into, such as a request: found also has the fields that With added to
// a context made from the returned one, for example the tenant that only the sign-in knew.
func Collect(ctx context.Context) (_ context.Context, found func() []slog.Attr) {
	before, _ := ctx.Value(key{}).(known)
	told := &collected{fields: before.fields, around: before.told}
	ctx = context.WithValue(ctx, key{}, known{fields: before.fields, told: told})
	return ctx, func() []slog.Attr {
		told.mu.Lock()
		defer told.mu.Unlock()
		return told.fields
	}
}

func merge(before, fields []slog.Attr) []slog.Attr {
	all := make([]slog.Attr, 0, len(before)+len(fields))
	for _, f := range before {
		if !has(fields, f.Key) {
			all = append(all, f)
		}
	}
	for _, f := range fields {
		if f.Value.Kind() != slog.KindString || f.Value.String() != "" {
			all = append(all, f)
		}
	}
	return all
}

func has(fields []slog.Attr, key string) bool {
	return slices.ContainsFunc(fields, func(f slog.Attr) bool { return f.Key == key })
}

// Handler adds the fields of the context to each line that does not have them already.
func Handler(next slog.Handler) slog.Handler { return handler{next: next} }

type handler struct {
	next slog.Handler
	// own are the keys that slog.With gave.
	own []string
}

func (h handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h handler) Handle(ctx context.Context, line slog.Record) error {
	fields := Fields(ctx)
	if len(fields) == 0 {
		return h.next.Handle(ctx, line)
	}
	own := slices.Clone(h.own)
	line.Attrs(func(a slog.Attr) bool {
		own = append(own, a.Key)
		return true
	})
	line = line.Clone()
	for _, f := range fields {
		if !slices.Contains(own, f.Key) {
			line.AddAttrs(f)
		}
	}
	return h.next.Handle(ctx, line)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	own := slices.Clone(h.own)
	for _, a := range attrs {
		own = append(own, a.Key)
	}
	return handler{next: h.next.WithAttrs(attrs), own: own}
}

func (h handler) WithGroup(name string) slog.Handler {
	return handler{next: h.next.WithGroup(name), own: h.own}
}

// New is a logger as LOG_LEVEL (debug, info, warn or error; info by default) and LOG_FORMAT (text or json; text by
// default) say. json is for a store that searches in fields.
func New(out io.Writer) *slog.Logger {
	options := &slog.HandlerOptions{Level: slog.LevelInfo}
	switch env.String("LOG_LEVEL", "") {
	case "debug":
		options.Level = slog.LevelDebug
	case "warn":
		options.Level = slog.LevelWarn
	case "error":
		options.Level = slog.LevelError
	}
	if strings.EqualFold(env.String("LOG_FORMAT", ""), "json") {
		return slog.New(Handler(slog.NewJSONHandler(out, options)))
	}
	return slog.New(Handler(slog.NewTextHandler(out, options)))
}

// Init makes New the logger of this program, on standard error. app.Main and app.Run do it themselves.
func Init() { slog.SetDefault(New(os.Stderr)) }
