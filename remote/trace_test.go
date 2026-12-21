package remote_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	monty "github.com/mdfranz/gomonty"
	"github.com/mdfranz/gomonty/remote"
	"github.com/mdfranz/gomonty/remote/internal/fakeworker"
	montyv1 "github.com/mdfranz/gomonty/remote/internal/montyv1"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type recordedTrace struct {
	kind        string
	traceParent *string
}

func recordTraceParent(dst *[]recordedTrace, mu *sync.Mutex, kind string, req *montyv1.ClientRequest) {
	mu.Lock()
	defer mu.Unlock()
	var tp *string
	if req.Traceparent != nil {
		v := *req.Traceparent
		tp = &v
	}
	*dst = append(*dst, recordedTrace{kind: kind, traceParent: tp})
}

func TestTraceParentOmittedWithoutSpan(t *testing.T) {
	var mu sync.Mutex
	var got []recordedTrace

	conn := fakeworker.Start(t, func(s *fakeworker.Stream) {
		for {
			req := s.Recv()
			if req == nil {
				return
			}
			switch req.Kind.(type) {
			case *montyv1.ClientRequest_Configure:
				recordTraceParent(&got, &mu, "configure", req)
				s.Send(fakeworker.Ok())
			case *montyv1.ClientRequest_Feed:
				recordTraceParent(&got, &mu, "feed", req)
				s.Send(fakeworker.Complete(0, fakeworker.Int(1)))
			case *montyv1.ClientRequest_Dump:
				recordTraceParent(&got, &mu, "dump", req)
				s.Send(fakeworker.Dumped([]byte("snap")))
			case *montyv1.ClientRequest_Reset_:
				recordTraceParent(&got, &mu, "reset", req)
				s.Send(fakeworker.Ok())
			}
		}
	})

	repl, err := monty.NewRepl(monty.ReplOptions{
		ScriptName: "trace_test.py",
		Backend:    remote.NewBackend(remote.NewGRPCTransport(conn, token)),
	})
	if err != nil {
		t.Fatalf("NewRepl: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	val, err := repl.FeedRun(ctx, "1", monty.FeedOptions{})
	wantInt(t, val, err, 1)

	if _, err := repl.Dump(); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if err := repl.Reset(ctx); err != nil {
		t.Fatalf("Reset: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// NewRepl configures once, then FeedRun, Dump, Reset (+ reconfigure).
	if len(got) != 5 {
		t.Fatalf("recorded %d requests, want 5: %+v", len(got), got)
	}
	for _, r := range got {
		if r.traceParent != nil {
			t.Errorf("%s traceparent = %q, want nil without span in context", r.kind, *r.traceParent)
		}
	}
}

func TestTraceParentPropagatedFromSpanContext(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	tracer := tp.Tracer("remote-test")

	var mu sync.Mutex
	var got []recordedTrace

	conn := fakeworker.Start(t, func(s *fakeworker.Stream) {
		for {
			req := s.Recv()
			if req == nil {
				return
			}
			switch req.Kind.(type) {
			case *montyv1.ClientRequest_Configure:
				recordTraceParent(&got, &mu, "configure", req)
				s.Send(fakeworker.Ok())
			case *montyv1.ClientRequest_Feed:
				recordTraceParent(&got, &mu, "feed", req)
				s.Send(fakeworker.CallsHost("ping"))
			case *montyv1.ClientRequest_ResumeCall:
				recordTraceParent(&got, &mu, "resume_call", req)
				s.Send(fakeworker.Complete(0, fakeworker.Int(42)))
			case *montyv1.ClientRequest_Reset_:
				recordTraceParent(&got, &mu, "reset", req)
				s.Send(fakeworker.Ok())
			}
		}
	})

	repl, err := monty.NewRepl(monty.ReplOptions{
		ScriptName: "trace_test.py",
		Backend:    remote.NewBackend(remote.NewGRPCTransport(conn, token)),
	})
	if err != nil {
		t.Fatalf("NewRepl: %v", err)
	}

	parentCtx, parentSpan := tracer.Start(context.Background(), "caller")
	sc := parentSpan.SpanContext()
	wantTP := fmt.Sprintf("00-%s-%s-%s", sc.TraceID(), sc.SpanID(), sc.TraceFlags())

	var hostChildTraceID trace.TraceID
	var hostChildParentID trace.SpanID
	val, err := repl.FeedRun(parentCtx, "ping()", monty.FeedOptions{
		Functions: map[string]monty.ExternalFunction{
			"ping": func(callCtx context.Context, _ monty.Call) (monty.Result, error) {
				_, child := tracer.Start(callCtx, "host.ping")
				hostChildTraceID = child.SpanContext().TraceID()
				hostChildParentID = trace.SpanContextFromContext(callCtx).SpanID()
				child.End()
				return monty.Return(monty.None()), nil
			},
		},
	})
	wantInt(t, val, err, 42)

	if err := repl.Reset(parentCtx); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	parentSpan.End()

	mu.Lock()
	defer mu.Unlock()
	// NewRepl configures once, then FeedRun, Dump, Reset (+ reconfigure).
	if len(got) != 5 {
		t.Fatalf("recorded %d requests, want 5: %+v", len(got), got)
	}
	if got[0].kind != "configure" || got[0].traceParent != nil {
		t.Errorf("configure request = %+v, want nil traceparent (NewRepl takes no ctx)", got[0])
	}
	for _, r := range got[1:] {
		if r.traceParent == nil {
			t.Fatalf("%s traceparent is nil, want %q", r.kind, wantTP)
		}
		if *r.traceParent != wantTP {
			t.Errorf("%s traceparent = %q, want %q", r.kind, *r.traceParent, wantTP)
		}
		parts := strings.Split(*r.traceParent, "-")
		if len(parts) != 4 || parts[0] != "00" || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
			t.Errorf("%s traceparent = %q, invalid W3C format", r.kind, *r.traceParent)
		}
	}

	if hostChildTraceID != sc.TraceID() {
		t.Errorf("host child TraceID = %s, want %s", hostChildTraceID, sc.TraceID())
	}
	if hostChildParentID != sc.SpanID() {
		t.Errorf("host callback parent SpanID = %s, want %s", hostChildParentID, sc.SpanID())
	}

	ended := exporter.GetSpans()
	if len(ended) != 2 {
		t.Fatalf("recorded %d spans, want 2 (caller + host.ping)", len(ended))
	}
	if ended[0].Name != "host.ping" || ended[0].Parent.SpanID() != sc.SpanID() {
		t.Errorf("host span = %+v, want host.ping under parent %s", ended[0].Name, sc.SpanID())
	}
}

// A traceparent on a suspension parents the host's work answering it; an absent
// or malformed one leaves the caller's span in place.
func TestInboundTraceparent(t *testing.T) {
	const (
		callerTrace = "11111111111111111111111111111111"
		workerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
		workerSpan  = "00f067aa0ba902b7"
	)
	traceID, _ := trace.TraceIDFromHex(callerTrace)
	spanID, _ := trace.SpanIDFromHex("2222222222222222")
	caller := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})

	str := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		header *string
		want   string
	}{
		"valid":     {str("00-" + workerTrace + "-" + workerSpan + "-01"), workerTrace},
		"absent":    {nil, callerTrace},
		"malformed": {str("00-nonsense-01"), callerTrace},
		"zero ids":  {str("00-00000000000000000000000000000000-0000000000000000-01"), callerTrace},
	} {
		t.Run(name, func(t *testing.T) {
			repl := newRepl(t, serve(func(s *fakeworker.Stream, _ int, _ *montyv1.Feed) {
				send := func(event *montyv1.WorkerEvent) {
					event.Traceparent = tc.header
					s.Send(event)
				}
				send(fakeworker.CallsHost("later"))
				if s.RecvResumeCall() == nil {
					return
				}
				send(fakeworker.OS(2, &montyv1.OsCall{Call: &montyv1.OsCall_GetEnviron{GetEnviron: &montyv1.Unit{}}}))
				if s.RecvResumeCall() == nil {
					return
				}
				send(fakeworker.ResolveFutures(1))
				if s.RecvResumeFutures() == nil {
					return
				}
				s.Send(fakeworker.Complete(0, fakeworker.Int(1)))
			}))

			var mu sync.Mutex
			seen := map[string]trace.SpanContext{}
			record := func(kind string, ctx context.Context) {
				mu.Lock()
				defer mu.Unlock()
				seen[kind] = trace.SpanContextFromContext(ctx)
				if _, ok := ctx.Deadline(); !ok {
					t.Errorf("%s context lost the caller's deadline", kind)
				}
			}
			ctx, cancel := context.WithTimeout(trace.ContextWithSpanContext(context.Background(), caller), 5*time.Second)
			defer cancel()
			val, err := repl.FeedRun(ctx, "x", monty.FeedOptions{
				Functions: map[string]monty.ExternalFunction{
					"later": func(ctx context.Context, _ monty.Call) (monty.Result, error) {
						record("function", ctx)
						return monty.Pending(recordingWaiter(func(ctx context.Context) { record("future", ctx) })), nil
					},
				},
				OS: func(ctx context.Context, _ monty.OSCall) (monty.Result, error) {
					record("os", ctx)
					return monty.Return(monty.None()), nil
				},
			})
			wantInt(t, val, err, 1)

			mu.Lock()
			defer mu.Unlock()
			for _, kind := range []string{"function", "os", "future"} {
				sc := seen[kind]
				if got := sc.TraceID().String(); got != tc.want {
					t.Errorf("%s trace id = %q, want %q", kind, got, tc.want)
				}
				// A real worker shares the caller's trace id, so only the span
				// id and the remote flag show that the parent changed.
				fromWorker := tc.want == workerTrace
				wantSpan := caller.SpanID().String()
				if fromWorker {
					wantSpan = workerSpan
				}
				if got := sc.SpanID().String(); got != wantSpan {
					t.Errorf("%s span id = %q, want %q", kind, got, wantSpan)
				}
				if sc.IsRemote() != fromWorker {
					t.Errorf("%s remote = %v, want %v", kind, sc.IsRemote(), fromWorker)
				}
			}
		})
	}
}

type recordingWaiter func(context.Context)

func (w recordingWaiter) Wait(ctx context.Context) monty.Result {
	w(ctx)
	return monty.Return(monty.None())
}
