// Package spans says where the time of a request went, to any store that speaks OpenTelemetry. Without
// OTEL_EXPORTER_OTLP_ENDPOINT, which is the default, it does nothing at all.
//
// The ids are those of httpx.TraceContext, so a line of the log and a span of the same work have the same trace_id. metap
// makes spans of requests, calls, statements and jobs itself. A program with a protocol of its own does the same with Enter
// for what comes in, and Start for what goes out.
//
// The small parts of work, such as statements, are most of the spans, and nobody reads those of a request that was quick. So
// Past keeps them here, and they are only sent when the request, job or message that they belong to failed, or took
// TRACE_PARTS_MS (default 100) or longer.
//
// No span has a value of a statement, a path or a body.
package spans

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// Kind says on which side of a call the work is.
type Kind = trace.SpanKind

// The kinds.
const (
	Server   = trace.SpanKindServer
	Client   = trace.SpanKindClient
	Consumer = trace.SpanKindConsumer
	Producer = trace.SpanKindProducer
	Internal = trace.SpanKindInternal
)

const (
	// flushLimit is how long a program that ends waits for the store to take the last spans.
	flushLimit = 3 * time.Second
	// waiting is how many spans wait for the next sending. More than that are lost, and no request ever waits for them.
	waiting = 8192
	// defaultParts is TRACE_PARTS_MS without a setting.
	defaultParts = 100 * time.Millisecond
)

// tracer is nil while there are no spans.
var tracer atomic.Pointer[trace.Tracer]

// partsFrom is TRACE_PARTS_MS.
var partsFrom atomic.Int64

// Init starts the sending of spans, when OTEL_EXPORTER_OTLP_ENDPOINT names who takes them (OTLP over HTTP), and flush sends
// the last ones. service is the name of the program, unless OTEL_SERVICE_NAME has another one. OTEL_TRACES_SAMPLER and the
// other settings of OpenTelemetry work too. app.Run and observe.Serve do it themselves.
func Init(ctx context.Context, service string) (flush func(), err error) {
	if env.String("OTEL_EXPORTER_OTLP_ENDPOINT", "") == "" &&
		env.String("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "") == "" {
		return func() {}, nil
	}
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("sending spans: %w", err)
	}
	otel.SetErrorHandler(&complaints{})
	return use(ctx, service, sdk.NewBatchSpanProcessor(exporter,
		sdk.WithMaxQueueSize(env.Int("OTEL_BSP_MAX_QUEUE_SIZE", waiting)),
	))
}

// On reports whether spans are sent.
func On() bool { return tracer.Load() != nil }

// use sends spans to processor until flush.
func use(
	ctx context.Context,
	service string,
	processor sdk.SpanProcessor,
) (flush func(), err error) {
	host, _ := os.Hostname()
	about, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", service),
			attribute.String("service.version", env.String("SERVICE_VERSION", "")),
			attribute.String("service.instance.id", host),
		),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, fmt.Errorf("the settings of the spans: %w", err)
	}
	// Not made the one of the whole process, as libraries would then send spans that nobody asked for.
	provider := sdk.NewTracerProvider(
		sdk.WithSpanProcessor(processor), sdk.WithResource(about), sdk.WithIDGenerator(ids{}),
	)
	partsFrom.Store(int64(env.Millis("TRACE_PARTS_MS", defaultParts)))
	made := provider.Tracer("github.com/metap-org/metap")
	tracer.Store(&made)
	return func() {
		tracer.CompareAndSwap(&made, nil)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushLimit)
		defer cancel()
		if err := provider.Shutdown(ctx); err != nil {
			slog.WarnContext(ctx, "the last spans are lost", standard.LogError, err)
		}
	}, nil
}

// complaints logs that spans cannot be sent, at most once a minute.
type complaints struct{ last atomic.Int64 }

func (c *complaints) Handle(err error) {
	now, last := time.Now().Unix(), c.last.Load()
	if now-last < 60 || !c.last.CompareAndSwap(last, now) {
		return
	}
	slog.Warn("spans are lost", standard.LogError, err)
}

type (
	wantedKey struct{}
	insideKey struct{}
)

// ids gives a span the ids that the log already has.
type ids struct{}

func (ids) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if wanted, ok := ctx.Value(wantedKey{}).(trace.SpanContext); ok {
		return wanted.TraceID(), wanted.SpanID()
	}
	var id trace.TraceID
	_, _ = rand.Read(id[:])
	return id, random()
}

func (ids) NewSpanID(ctx context.Context, _ trace.TraceID) trace.SpanID {
	if wanted, ok := ctx.Value(wantedKey{}).(trace.SpanContext); ok {
		return wanted.SpanID()
	}
	return random()
}

func random() (id trace.SpanID) {
	_, _ = rand.Read(id[:])
	return id
}

// Span is some work. A nil one is that of a program without spans, and all methods do nothing then.
type Span struct {
	of    trace.Span
	name  string
	kind  Kind
	began time.Time
	// parts is nil in a span that Start made: its parts are those of the work around it.
	parts *parts
}

type (
	// place is where in a trace a context is.
	place struct {
		of    trace.Span
		parts *parts
	}
	// part is a span that is over and not yet sent.
	part struct {
		of           trace.Span
		kind         Kind
		name         string
		began, ended time.Time
		fields       []slog.Attr
	}
	// parts are those of one request, job or message.
	parts struct {
		began time.Time
		mu    sync.Mutex
		held  *[]part
		// over is set once the work ended and was not worth its parts.
		over bool
	}
)

// room has lists for the parts of the next work, as growing a new one each time costs more than all else here.
var room = sync.Pool{New: func() any { list := make([]part, 0, 16); return &list }}

// giveBack empties a list for the next work. A long one is left to the garbage collector.
func giveBack(list *[]part) {
	if list == nil || cap(*list) > 256 {
		return
	}
	clear(*list)
	*list = (*list)[:0]
	room.Put(list)
}

func (p part) send(with trace.Tracer) {
	_, of := with.Start(
		trace.ContextWithSpan(context.Background(), p.of), p.name,
		trace.WithSpanKind(p.kind), trace.WithTimestamp(p.began),
		trace.WithAttributes(attributes(p.fields)...),
	)
	of.End(trace.WithTimestamp(p.ended))
}

// add keeps one, or sends all as soon as the work is a long one. So few wait here, also in a job of an hour.
func (p *parts) add(with trace.Tracer, one part) {
	p.mu.Lock()
	if p.over {
		p.mu.Unlock()
		return
	}
	if p.held == nil {
		p.held = room.Get().(*[]part)
	}
	*p.held = append(*p.held, one)
	p.mu.Unlock()
	if p.long(one.ended) {
		p.send(with)
	}
}

func (p *parts) long(now time.Time) bool {
	return now.Sub(p.began) >= time.Duration(partsFrom.Load())
}

func (p *parts) send(with trace.Tracer) {
	p.mu.Lock()
	all := p.held
	p.held = nil
	p.mu.Unlock()
	if all == nil {
		return
	}
	for _, one := range *all {
		one.send(with)
	}
	giveBack(all)
}

// end is for the end of the work.
func (p *parts) end(failed bool) {
	if with := tracer.Load(); with != nil && (failed || p.long(time.Now())) {
		p.send(*with)
		return
	}
	p.mu.Lock()
	quick := p.held
	p.held, p.over = nil, true
	p.mu.Unlock()
	giveBack(quick)
}

// Enter is for work that came from outside, such as a request, a job or a message: the hop that ctx names
// (httpx.CurrentTrace), or the first one of a new trace. Whoever calls it ends the span.
func Enter(
	ctx context.Context,
	kind Kind,
	name string,
	fields ...slog.Attr,
) (context.Context, *Span) {
	with := tracer.Load()
	if with == nil {
		return ctx, nil
	}
	return enter(ctx, *with, kind, name, time.Now(), trace.WithAttributes(attributes(fields)...))
}

func enter(
	ctx context.Context,
	with trace.Tracer,
	kind Kind,
	name string,
	began time.Time,
	options ...trace.SpanStartOption,
) (context.Context, *Span) {
	from := context.Background()
	if hop, ok := httpx.CurrentTrace(ctx); ok {
		traceID, _ := trace.TraceIDFromHex(hop.TraceID)
		if own, err := trace.SpanIDFromHex(hop.SpanID); err == nil {
			from = context.WithValue(
				from,
				wantedKey{},
				trace.NewSpanContext(trace.SpanContextConfig{
					TraceID: traceID, SpanID: own,
				}),
			)
		}
		if parent, err := trace.SpanIDFromHex(hop.ParentSpanID); err == nil {
			flags := trace.TraceFlags(0).WithSampled(hop.Sampled)
			from = trace.ContextWithRemoteSpanContext(
				from,
				trace.NewSpanContext(trace.SpanContextConfig{
					TraceID: traceID, SpanID: parent, TraceFlags: flags, Remote: true,
				}),
			)
		}
	}
	own := &parts{began: began}
	ctx, span := begin(ctx, from, with, kind, name, began, own, options...)
	span.parts = own
	return ctx, span
}

// Start is for a part of the work that ctx is in, such as a call to another program. It does nothing outside of such work.
func Start(
	ctx context.Context,
	kind Kind,
	name string,
	fields ...slog.Attr,
) (context.Context, *Span) {
	with, around := tracer.Load(), current(ctx)
	if with == nil || around.of == nil {
		return ctx, nil
	}
	return begin(
		ctx,
		trace.ContextWithSpan(context.Background(), around.of),
		*with,
		kind,
		name,
		time.Now(),
		around.parts,
		trace.WithAttributes(attributes(fields)...),
	)
}

// begin starts a span as from says, and returns ctx with it.
func begin(
	ctx, from context.Context, with trace.Tracer, kind Kind, name string, began time.Time,
	held *parts, options ...trace.SpanStartOption,
) (context.Context, *Span) {
	_, of := with.Start(
		from,
		name,
		append(options, trace.WithSpanKind(kind), trace.WithTimestamp(began))...)
	parent := ""
	if before := trace.SpanContextFromContext(from); before.HasSpanID() {
		parent = before.SpanID().String()
	}
	own := of.SpanContext()
	ctx = httpx.WithTraceContext(ctx, httpx.TraceContext{
		TraceID: own.TraceID().
			String(),
		ParentSpanID: parent,
		SpanID:       own.SpanID().String(),
		Sampled:      own.IsSampled(),
	})
	return context.WithValue(ctx, insideKey{}, place{of: of, parts: held}),
		&Span{of: of, name: name, kind: kind, began: began}
}

func current(ctx context.Context) place {
	at, _ := ctx.Value(insideKey{}).(place)
	return at
}

// Past is Start for a part that is over: it began at that time and ends now. Whether it is sent is known when the work around
// it ends, see TRACE_PARTS_MS. It costs nothing where nobody looks.
func Past(ctx context.Context, kind Kind, name string, began time.Time, fields ...slog.Attr) {
	with := tracer.Load()
	if with == nil || !Inside(ctx) {
		return
	}
	at := current(ctx)
	at.parts.add(*with, part{
		of: at.of, kind: kind, name: name, began: began, ended: time.Now(), fields: fields,
	})
}

// Inside reports whether ctx is in work whose spans are kept, for whoever has to do something for a span.
func Inside(ctx context.Context) bool {
	of := current(ctx).of
	return of != nil && of.IsRecording()
}

// Recorded is the id of the trace of ctx, and "" when nobody keeps it.
func Recorded(ctx context.Context) string {
	if !Inside(ctx) {
		return ""
	}
	return current(ctx).of.SpanContext().TraceID().String()
}

// Set adds fields.
func (s *Span) Set(fields ...slog.Attr) {
	if s != nil && s.of.IsRecording() {
		s.of.SetAttributes(attributes(fields)...)
	}
}

// Name replaces the name, for work whose name is only known later. It must be one of few.
func (s *Span) Name(name string) {
	if s != nil {
		s.name = name
		s.of.SetName(name)
	}
}

// End ends the span. problem says what failed, and is empty when nothing did.
func (s *Span) End(problem string) {
	if s == nil {
		return
	}
	if problem != "" {
		s.of.SetStatus(codes.Error, problem)
	}
	if s.parts != nil {
		s.parts.end(problem != "")
	}
	s.of.End()
}

// For is for work that was done for several at once: it writes the same work, until now, into the trace of ctx too, with a
// link to s.
func (s *Span) For(ctx context.Context, problem string, fields ...slog.Attr) {
	with := tracer.Load()
	if s == nil || with == nil {
		return
	}
	_, same := enter(
		ctx,
		*with,
		s.kind,
		s.name,
		s.began,
		trace.WithAttributes(
			attributes(fields)...),
		trace.WithLinks(trace.Link{SpanContext: s.of.SpanContext()}),
	)
	same.End(problem)
}

func attributes(fields []slog.Attr) []attribute.KeyValue {
	all := make([]attribute.KeyValue, 0, len(fields))
	for _, f := range fields {
		switch f.Value.Kind() {
		case slog.KindInt64:
			all = append(all, attribute.Int64(f.Key, f.Value.Int64()))
		case slog.KindBool:
			all = append(all, attribute.Bool(f.Key, f.Value.Bool()))
		case slog.KindDuration:
			all = append(all, attribute.Int64(f.Key, f.Value.Duration().Milliseconds()))
		default:
			// One text that is no UTF-8 would lose all spans that are sent with it.
			if text := strings.ToValidUTF8(f.Value.String(), "?"); text != "" {
				all = append(all, attribute.String(f.Key, text))
			}
		}
	}
	return all
}
