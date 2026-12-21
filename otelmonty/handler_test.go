package otelmonty_test

import (
	"context"
	"errors"
	"testing"
	"time"

	monty "github.com/mdfranz/gomonty"
	"github.com/mdfranz/gomonty/otelmonty"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// newTestHandler returns an otelmonty.Handler wired to an in-memory span
// recorder, plus the recorder itself for assertions.
func newTestHandler() (otelmonty.Handler, *tracetest.SpanRecorder) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	return otelmonty.Handler{Tracer: tp.Tracer("test")}, recorder
}

func findSpan(spans []sdktrace.ReadOnlySpan, name string) sdktrace.ReadOnlySpan {
	for _, s := range spans {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

func attrValue(span sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, a := range span.Attributes() {
		if string(a.Key) == key {
			return a.Value.Emit(), true
		}
	}
	return "", false
}

func TestHandlerSuccessfulRun(t *testing.T) {
	runner, err := monty.New(`host_value()`, monty.CompileOptions{ScriptName: "ok.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	handler, recorder := newTestHandler()
	_, err = runner.Run(context.Background(), monty.RunOptions{
		Telemetry: handler,
		Functions: map[string]monty.ExternalFunction{
			"host_value": func(context.Context, monty.Call) (monty.Result, error) {
				return monty.Return(monty.Int(1)), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	spans := recorder.Ended()
	root := findSpan(spans, "monty.run")
	if root == nil {
		t.Fatal("no monty.run span recorded")
	}
	if root.Status().Code.String() == "Error" {
		t.Errorf("successful run got Error status: %+v", root.Status())
	}
	if script, ok := attrValue(root, "monty.script_name"); !ok || script != "ok.py" {
		t.Errorf("monty.script_name = %q, %v, want \"ok.py\", true", script, ok)
	}

	call := findSpan(spans, "monty.call")
	if call == nil {
		t.Fatal("no monty.call span recorded")
	}
	if call.Parent().SpanID() != root.SpanContext().SpanID() {
		t.Errorf("monty.call parent = %v, want root span %v", call.Parent().SpanID(), root.SpanContext().SpanID())
	}
}

func TestHandlerChildSpanAttachesUnderCallback(t *testing.T) {
	runner, err := monty.New(`host_value()`, monty.CompileOptions{ScriptName: "child.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	handler, recorder := newTestHandler()
	_, err = runner.Run(context.Background(), monty.RunOptions{
		Telemetry: handler,
		Functions: map[string]monty.ExternalFunction{
			"host_value": func(ctx context.Context, _ monty.Call) (monty.Result, error) {
				_, span := handler.Tracer.Start(ctx, "downstream.http")
				span.End()
				return monty.Return(monty.Int(1)), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	spans := recorder.Ended()
	call := findSpan(spans, "monty.call")
	downstream := findSpan(spans, "downstream.http")
	if call == nil || downstream == nil {
		t.Fatalf("expected monty.call and downstream.http spans, got %d spans", len(spans))
	}
	if downstream.Parent().SpanID() != call.SpanContext().SpanID() {
		t.Errorf("downstream.http parent = %v, want monty.call %v", downstream.Parent().SpanID(), call.SpanContext().SpanID())
	}
}

func TestHandlerRuntimeErrorSetsErrorStatus(t *testing.T) {
	runner, err := monty.New(`raise ValueError("boom")`, monty.CompileOptions{ScriptName: "error.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	handler, recorder := newTestHandler()
	_, runErr := runner.Run(context.Background(), monty.RunOptions{Telemetry: handler})
	if runErr == nil {
		t.Fatal("expected a runtime error")
	}

	root := findSpan(recorder.Ended(), "monty.run")
	if root == nil {
		t.Fatal("no monty.run span recorded")
	}
	if root.Status().Code.String() != "Error" {
		t.Errorf("root span status = %v, want Error", root.Status())
	}
	if len(root.Events()) == 0 {
		t.Error("expected span.RecordError to add an exception event")
	}
}

func TestHandlerContextCancellation(t *testing.T) {
	runner, err := monty.New(`host_wait()`, monty.CompileOptions{ScriptName: "cancel.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	handler, recorder := newTestHandler()
	_, runErr := runner.Run(ctx, monty.RunOptions{
		Telemetry: handler,
		Functions: map[string]monty.ExternalFunction{
			"host_wait": func(ctx context.Context, _ monty.Call) (monty.Result, error) {
				cancel()
				<-ctx.Done()
				return monty.Result{}, ctx.Err()
			},
		},
	})
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", runErr)
	}

	root := findSpan(recorder.Ended(), "monty.run")
	if root == nil {
		t.Fatal("no monty.run span recorded")
	}
	if root.Status().Code.String() != "Error" {
		t.Errorf("root span status = %v, want Error", root.Status())
	}
}

func TestHandlerNoPayloadRecordedByDefault(t *testing.T) {
	runner, err := monty.New(`host_echo("secret")`, monty.CompileOptions{ScriptName: "no-payload.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	handler, recorder := newTestHandler()
	_, runErr := runner.Run(context.Background(), monty.RunOptions{
		Telemetry: handler,
		// TelemetryOptions left at its zero value: RecordArguments/
		// RecordOutputs both default to false.
		Inputs: map[string]monty.Value{"password": monty.String("hunter2")},
		Functions: map[string]monty.ExternalFunction{
			"host_echo": func(context.Context, monty.Call) (monty.Result, error) {
				return monty.Return(monty.String("also-secret")), nil
			},
		},
	})
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}

	for _, span := range recorder.Ended() {
		for _, key := range []string{"monty.inputs", "monty.arguments", "monty.output"} {
			if v, ok := attrValue(span, key); ok {
				t.Errorf("span %s has %s = %q despite RecordArguments/RecordOutputs being unset", span.Name(), key, v)
			}
		}
	}
}

func TestHandlerPayloadOptIn(t *testing.T) {
	runner, err := monty.New(`host_echo("hello")`, monty.CompileOptions{ScriptName: "payload.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	handler, recorder := newTestHandler()
	_, runErr := runner.Run(context.Background(), monty.RunOptions{
		Telemetry: handler,
		TelemetryOptions: monty.TelemetryOptions{
			RecordArguments: true,
			RecordOutputs:   true,
		},
		Functions: map[string]monty.ExternalFunction{
			"host_echo": func(_ context.Context, call monty.Call) (monty.Result, error) {
				return monty.Return(call.Args[0]), nil
			},
		},
	})
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}

	call := findSpan(recorder.Ended(), "monty.call")
	if call == nil {
		t.Fatal("no monty.call span recorded")
	}
	if _, ok := attrValue(call, "monty.arguments"); !ok {
		t.Error("expected monty.arguments to be set with RecordArguments enabled")
	}
	if _, ok := attrValue(call, "monty.output"); !ok {
		t.Error("expected monty.output to be set with RecordOutputs enabled")
	}
}

func TestHandlerCallbackExceptionSetsErrorStatus(t *testing.T) {
	runner, err := monty.New(`host_raise()`, monty.CompileOptions{ScriptName: "callback-exception.py"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	handler, recorder := newTestHandler()
	arg := "bad input"
	_, runErr := runner.Run(context.Background(), monty.RunOptions{
		Telemetry: handler,
		Functions: map[string]monty.ExternalFunction{
			"host_raise": func(context.Context, monty.Call) (monty.Result, error) {
				return monty.Raise(monty.Exception{Type: "ValueError", Arg: &arg}), nil
			},
		},
	})
	if runErr == nil {
		t.Fatal("expected the raised exception to surface as a run error")
	}

	call := findSpan(recorder.Ended(), "monty.call")
	if call == nil {
		t.Fatal("no monty.call span recorded")
	}
	if call.Status().Code.String() != "Error" {
		t.Errorf("monty.call status = %v, want Error for a raised exception", call.Status())
	}
	if excType, ok := attrValue(call, "monty.exception_type"); !ok || excType != "ValueError" {
		t.Errorf("monty.exception_type = %q, %v, want \"ValueError\", true", excType, ok)
	}
}

// StartWait/WaitSpan.End are exercised by calling Handler's exported methods
// directly rather than through Runner.Run: there's no verified live-script
// trigger for the future-wait dispatch path from outside the core module
// (see telemetry_test.go's panickingHandler doc comment in the root
// package for the same constraint on the in-tree fake handlers), but
// StartWait/WaitSpan.End are ordinary exported methods, so a black-box
// unit test can invoke them without going through a real Run call at all.
func TestHandlerWaitSpanSuccess(t *testing.T) {
	handler, recorder := newTestHandler()
	ctx, span := handler.StartWait(context.Background(), monty.WaitInfo{PendingCallIDs: []uint32{7, 9}})
	span.End(nil)
	_ = ctx

	wait := findSpan(recorder.Ended(), "monty.wait")
	if wait == nil {
		t.Fatal("no monty.wait span recorded")
	}
	if wait.Status().Code.String() == "Error" {
		t.Errorf("successful wait got Error status: %+v", wait.Status())
	}
	if ids, ok := attrValue(wait, "monty.pending_call_ids"); !ok || ids != "[7,9]" {
		t.Errorf("monty.pending_call_ids = %q, %v, want \"[7,9]\", true", ids, ok)
	}
}

func TestHandlerWaitSpanFailure(t *testing.T) {
	handler, recorder := newTestHandler()
	_, span := handler.StartWait(context.Background(), monty.WaitInfo{PendingCallIDs: []uint32{1}})
	span.End(context.Canceled)

	wait := findSpan(recorder.Ended(), "monty.wait")
	if wait == nil {
		t.Fatal("no monty.wait span recorded")
	}
	if wait.Status().Code.String() != "Error" {
		t.Errorf("wait span status = %v, want Error", wait.Status())
	}
	if len(wait.Events()) == 0 {
		t.Error("expected span.RecordError to add an exception event")
	}
}

func TestHandlerRecordPrintAddsEventToActiveSpan(t *testing.T) {
	handler, recorder := newTestHandler()
	ctx, span := handler.Tracer.Start(context.Background(), "monty.run")
	handler.RecordPrint(ctx, "hello from python")
	span.End()

	root := findSpan(recorder.Ended(), "monty.run")
	if root == nil {
		t.Fatal("no monty.run span recorded")
	}
	events := root.Events()
	if len(events) != 1 || events[0].Name != "monty.print" {
		t.Fatalf("expected one monty.print event, got %+v", events)
	}
	found := false
	for _, a := range events[0].Attributes {
		if string(a.Key) == "monty.text" && a.Value.Emit() == "hello from python" {
			found = true
		}
	}
	if !found {
		t.Errorf("monty.print event missing monty.text attribute, got %+v", events[0].Attributes)
	}
}

func TestHandlerRecordPrintNoopWithoutActiveSpan(t *testing.T) {
	handler, _ := newTestHandler()
	// No panic, no span to attach to: RecordPrint must be a silent no-op.
	handler.RecordPrint(context.Background(), "orphaned print")
}

// TestHandlerCallbackSpanDirectError covers CallbackSpan.End's err != nil
// branch directly against the exported Handler/CallbackSpan methods. In
// practice dispatch.go's normalizeCallbackResult (dispatch.go:232-235)
// converts every error an ExternalFunction/OSHandler returns into a
// Raise()d Python exception before endCallbackSpan is ever called, so this
// branch is structurally unreachable through Runner.Run/Repl.FeedRun's
// public callback contract — the same reason slogCallbackSpan.End's err
// path is never exercised on the slog side either. TelemetryHandler's
// CallbackSpan.End still declares err error as part of its contract, so
// this is testing documented interface behavior, not dead code.
func TestHandlerCallbackSpanDirectError(t *testing.T) {
	handler, recorder := newTestHandler()
	ctx, span := handler.StartCallback(context.Background(), monty.CallbackInfo{FunctionName: "host_thing", CallID: 1})
	span.End(monty.Result{}, context.Canceled, monty.TruncatedPayload{})
	_ = ctx

	call := findSpan(recorder.Ended(), "monty.call")
	if call == nil {
		t.Fatal("no monty.call span recorded")
	}
	if call.Status().Code.String() != "Error" {
		t.Errorf("callback span status = %v, want Error", call.Status())
	}
	if len(call.Events()) == 0 {
		t.Error("expected span.RecordError to add an exception event")
	}
}

func TestHandlerZeroValueUsesDefaultTracer(t *testing.T) {
	var handler otelmonty.Handler // Tracer left nil: must fall back to otel.Tracer(instrumentationName).
	ctx, span := handler.StartExecution(context.Background(), monty.ExecutionInfo{ScriptName: "zero-value.py"})
	if span == nil {
		t.Fatal("StartExecution returned a nil span even with a zero-value Handler")
	}
	span.End(monty.Value{}, nil, monty.ExecutionTiming{}, monty.TruncatedPayload{})
	_ = ctx
}

func TestHandlerFeedRunUsesMontyFeedSpanName(t *testing.T) {
	repl, err := monty.NewRepl(monty.ReplOptions{ScriptName: "feed.py"})
	if err != nil {
		t.Fatalf("new repl: %v", err)
	}

	handler, recorder := newTestHandler()
	if _, err := repl.FeedRun(context.Background(), `1 + 1`, monty.FeedOptions{Telemetry: handler}); err != nil {
		t.Fatalf("feed run: %v", err)
	}

	if findSpan(recorder.Ended(), "monty.feed") == nil {
		t.Fatal("no monty.feed span recorded for Repl.FeedRun")
	}
}

func TestHandlerPrintCaptureOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts monty.TelemetryOptions
		want string
	}{
		{name: "default off"},
		{name: "enabled", opts: monty.TelemetryOptions{RecordPrint: true}, want: "secret\n"},
		{name: "truncated", opts: monty.TelemetryOptions{RecordPrint: true, MaxAttributeBytes: 3}, want: "sec"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, recorder := newTestHandler()
			runner, err := monty.New(`print("secret")`, monty.CompileOptions{})
			if err != nil {
				t.Fatal(err)
			}
			// Telemetry capture must also work without an ordinary Print callback.
			if _, err := runner.Run(context.Background(), monty.RunOptions{Telemetry: handler, TelemetryOptions: tc.opts}); err != nil {
				t.Fatal(err)
			}
			root := findSpan(recorder.Ended(), "monty.run")
			if root == nil {
				t.Fatal("no monty.run span recorded")
			}
			events := root.Events()
			if !tc.opts.RecordPrint {
				if len(events) != 0 {
					t.Errorf("unexpected events with print recording disabled: %+v", events)
				}
				return
			}
			if len(events) != 1 || events[0].Name != "monty.print" {
				t.Fatalf("expected one monty.print event, got %+v", events)
			}
			for _, attr := range events[0].Attributes {
				if string(attr.Key) == "monty.text" {
					if got := attr.Value.AsString(); got != tc.want {
						t.Errorf("print text = %q, want %q", got, tc.want)
					}
					return
				}
			}
			t.Fatal("missing monty.text attribute")
		})
	}
}

func TestHandlerTimingPreservesFractionalMilliseconds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		timing monty.ExecutionTiming
		want   [3]float64
	}{
		{name: "zero"},
		{name: "submillisecond", timing: monty.ExecutionTiming{Total: 448 * time.Microsecond, Callback: 100 * time.Microsecond, Wait: 48 * time.Microsecond}, want: [3]float64{0.1, 0.048, 0.3}},
		{name: "fractional", timing: monty.ExecutionTiming{Total: 4480 * time.Microsecond, Callback: 1100 * time.Microsecond, Wait: 1080 * time.Microsecond}, want: [3]float64{1.1, 1.08, 2.3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, recorder := newTestHandler()
			_, span := handler.StartExecution(context.Background(), monty.ExecutionInfo{})
			span.End(monty.None(), nil, tc.timing, monty.TruncatedPayload{})
			root := findSpan(recorder.Ended(), "monty.run")
			if root == nil {
				t.Fatal("no monty.run span recorded")
			}
			for i, key := range []string{"monty.callback_duration_ms", "monty.wait_duration_ms", "monty.python_duration_ms"} {
				found := false
				for _, a := range root.Attributes() {
					if string(a.Key) != key {
						continue
					}
					found = true
					if a.Value.Type() != attribute.FLOAT64 || a.Value.AsFloat64() != tc.want[i] {
						t.Errorf("%s = %v (%v), want float64 %v", key, a.Value.Emit(), a.Value.Type(), tc.want[i])
					}
				}
				if !found {
					t.Errorf("missing %s", key)
				}
			}
		})
	}
}

func TestHandlerRecordsWorkerStatsOnlyWhenReported(t *testing.T) {
	worker := func(attrs []attribute.KeyValue, key string) (attribute.Value, bool) {
		for _, a := range attrs {
			if string(a.Key) == key {
				return a.Value, true
			}
		}
		return attribute.Value{}, false
	}

	handler, recorder := newTestHandler()
	_, span := handler.StartExecution(context.Background(), monty.ExecutionInfo{})
	span.End(monty.None(), nil, monty.ExecutionTiming{Total: time.Millisecond}, monty.TruncatedPayload{})
	if root := findSpan(recorder.Ended(), "monty.run"); root == nil {
		t.Fatal("no monty.run span recorded")
	} else if _, ok := worker(root.Attributes(), "monty.worker.feed_duration_ms"); ok {
		t.Fatal("a run with no worker reported worker attributes")
	}

	handler, recorder = newTestHandler()
	_, span = handler.StartExecution(context.Background(), monty.ExecutionInfo{})
	span.End(monty.None(), nil, monty.ExecutionTiming{Worker: &monty.WorkerStats{
		FeedExecution: 1500 * time.Microsecond, SessionExecution: 12 * time.Millisecond, SessionID: "deadbeef",
	}}, monty.TruncatedPayload{})
	root := findSpan(recorder.Ended(), "monty.run")
	if root == nil {
		t.Fatal("no monty.run span recorded")
	}
	if v, ok := worker(root.Attributes(), "monty.worker.feed_duration_ms"); !ok || v.AsFloat64() != 1.5 {
		t.Errorf("feed duration = %v (found %v), want 1.5", v.Emit(), ok)
	}
	if v, ok := worker(root.Attributes(), "monty.worker.session_duration_ms"); !ok || v.AsFloat64() != 12 {
		t.Errorf("session duration = %v (found %v), want 12", v.Emit(), ok)
	}
	if v, ok := worker(root.Attributes(), "monty.worker.session_id"); !ok || v.AsString() != "deadbeef" {
		t.Errorf("session id = %v (found %v), want deadbeef", v.Emit(), ok)
	}
}

type traceFakeBackend struct {
	feedSC   trace.SpanContext
	resumeSC trace.SpanContext
}

func (b *traceFakeBackend) NewRunner(string, monty.CompileOptions) (monty.RunnerHandle, error) {
	return nil, errors.New("unsupported")
}

func (b *traceFakeBackend) LoadRunner([]byte) (monty.RunnerHandle, error) {
	return nil, errors.New("unsupported")
}

func (b *traceFakeBackend) NewRepl(monty.ReplOptions) (monty.ReplHandle, error) {
	return &traceFakeRepl{backend: b}, nil
}

func (b *traceFakeBackend) LoadProgress([]byte) monty.Step {
	return monty.Step{Err: errors.New("unsupported")}
}

type traceFakeRepl struct{ backend *traceFakeBackend }

func (r *traceFakeRepl) Close()                {}
func (r *traceFakeRepl) Dump() ([]byte, error) { return nil, errors.New("unsupported") }
func (r *traceFakeRepl) FeedStart(ctx context.Context, _ string, _ monty.FeedStartOptions) monty.Step {
	r.backend.feedSC = trace.SpanContextFromContext(ctx)
	return monty.Step{
		Progress: &traceFakeProgress{backend: r.backend},
		Desc: monty.ProgressDesc{
			Kind:         monty.ProgressFunctionCall,
			ScriptName:   "remote.py",
			IsRepl:       true,
			FunctionName: "tool",
			CallID:       1,
		},
	}
}

type traceFakeProgress struct{ backend *traceFakeBackend }

func (p *traceFakeProgress) Close()                {}
func (p *traceFakeProgress) Dump() ([]byte, error) { return nil, errors.New("unsupported") }
func (p *traceFakeProgress) TakeRepl() (monty.ReplHandle, error) {
	return &traceFakeRepl{backend: p.backend}, nil
}
func (p *traceFakeProgress) ResumeCall(ctx context.Context, _ monty.Result) monty.Step {
	p.backend.resumeSC = trace.SpanContextFromContext(ctx)
	if sink := monty.WorkerStatsSinkFromContext(ctx); sink != nil {
		sink(monty.WorkerStats{
			FeedExecution:    2 * time.Millisecond,
			SessionExecution: 5 * time.Millisecond,
			SessionID:        "remote-1",
		})
	}
	return monty.Step{
		Progress: &traceFakeProgress{backend: p.backend},
		Desc: monty.ProgressDesc{
			Kind:       monty.ProgressComplete,
			ScriptName: "remote.py",
			IsRepl:     true,
			Output:     monty.Int(7),
		},
		Repl: &traceFakeRepl{backend: p.backend},
	}
}
func (p *traceFakeProgress) ResumeLookup(context.Context, monty.Value, bool) monty.Step {
	return monty.Step{Err: errors.New("unexpected lookup")}
}
func (p *traceFakeProgress) ResumeFutures(context.Context, map[uint32]monty.Result) monty.Step {
	return monty.Step{Err: errors.New("unexpected futures")}
}

func TestHandlerRemoteFeedRunNestsUnderCallerSpanAndPropagatesContext(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	handler := otelmonty.Handler{Tracer: tp.Tracer("otelmonty-test")}
	backend := &traceFakeBackend{}
	repl, err := monty.NewRepl(monty.ReplOptions{ScriptName: "remote.py", Backend: backend})
	if err != nil {
		t.Fatalf("NewRepl: %v", err)
	}

	callerCtx, callerSpan := tp.Tracer("caller").Start(context.Background(), "http.request")
	var callbackSC trace.SpanContext
	val, err := repl.FeedRun(callerCtx, "tool()", monty.FeedOptions{
		Telemetry: handler,
		Functions: map[string]monty.ExternalFunction{
			"tool": func(cbCtx context.Context, _ monty.Call) (monty.Result, error) {
				callbackSC = trace.SpanContextFromContext(cbCtx)
				return monty.Return(monty.Int(3)), nil
			},
		},
	})
	callerSpan.End()
	if err != nil {
		t.Fatalf("FeedRun: %v", err)
	}
	if val.Raw() != int64(7) {
		t.Fatalf("FeedRun output = %#v, want 7", val.Raw())
	}

	byName := make(map[string]tracetest.SpanStub)
	for _, s := range exporter.GetSpans() {
		byName[s.Name] = s
	}
	caller, ok := byName["http.request"]
	feed, okFeed := byName["monty.feed"]
	call, okCall := byName["monty.call"]
	if !ok || !okFeed || !okCall {
		t.Fatalf("missing expected spans: %+v", byName)
	}

	if feed.SpanContext.TraceID() != caller.SpanContext.TraceID() {
		t.Errorf("monty.feed TraceID = %s, want caller %s", feed.SpanContext.TraceID(), caller.SpanContext.TraceID())
	}
	if feed.Parent.SpanID() != caller.SpanContext.SpanID() {
		t.Errorf("monty.feed parent = %s, want caller %s", feed.Parent.SpanID(), caller.SpanContext.SpanID())
	}
	if call.Parent.SpanID() != feed.SpanContext.SpanID() {
		t.Errorf("monty.call parent = %s, want monty.feed %s", call.Parent.SpanID(), feed.SpanContext.SpanID())
	}
	if backend.feedSC.SpanID() != feed.SpanContext.SpanID() || backend.resumeSC.SpanID() != feed.SpanContext.SpanID() {
		t.Errorf("backend saw FeedStart=%s ResumeCall=%s, want monty.feed=%s",
			backend.feedSC.SpanID(), backend.resumeSC.SpanID(), feed.SpanContext.SpanID())
	}
	if callbackSC.SpanID() != call.SpanContext.SpanID() {
		t.Errorf("callback saw SpanID=%s, want monty.call=%s", callbackSC.SpanID(), call.SpanContext.SpanID())
	}

	attrs := make(map[string]attribute.Value)
	for _, a := range feed.Attributes {
		attrs[string(a.Key)] = a.Value
	}
	if v := attrs["monty.worker.session_id"]; v.AsString() != "remote-1" {
		t.Errorf("monty.worker.session_id = %q, want remote-1", v.AsString())
	}
	if v := attrs["monty.worker.feed_duration_ms"]; v.AsFloat64() != 2 {
		t.Errorf("monty.worker.feed_duration_ms = %v, want 2", v.Emit())
	}
	if v := attrs["monty.worker.session_duration_ms"]; v.AsFloat64() != 5 {
		t.Errorf("monty.worker.session_duration_ms = %v, want 5", v.Emit())
	}
}

func TestCompileErrorTelemetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record bool
	}{
		{name: "default"},
		{name: "message enabled", record: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, recorder := newTestHandler()
			ctx, parent := handler.Tracer.Start(context.Background(), "tool")
			defer parent.End()

			opts := monty.CompileOptions{
				ScriptName: "invalid.py",
				Telemetry:  handler,
				TelemetryOptions: monty.TelemetryOptions{
					RecordErrorMessage: tc.record,
					MaxAttributeBytes:  4,
				},
			}
			if _, err := monty.NewContext(ctx, "1 + 1", opts); err != nil {
				t.Fatalf("valid code: %v", err)
			}
			if spans := recorder.Ended(); len(spans) != 0 {
				t.Fatalf("valid code emitted %d spans", len(spans))
			}
			_, err := monty.NewContext(ctx, "def (", opts)
			var syntax *monty.SyntaxError
			if !errors.As(err, &syntax) {
				t.Fatalf("compile error = %v, want SyntaxError", err)
			}
			spans := recorder.Ended()
			if len(spans) != 1 || spans[0].Name() != "monty.compile" {
				t.Fatalf("expected one monty.compile span, got %v", spans)
			}
			span := spans[0]
			if span.Parent().SpanID() != parent.SpanContext().SpanID() {
				t.Fatal("compile span is missing its parent")
			}
			if status := span.Status(); status.Code != codes.Error || status.Description != "SyntaxError" {
				t.Errorf("status = %+v, want Error with SyntaxError", status)
			}
			if got, _ := attrValue(span, "monty.exception_type"); got != "SyntaxError" {
				t.Errorf("exception type = %q, want SyntaxError", got)
			}
			if got, _ := attrValue(span, "monty.script_name"); got != "invalid.py" {
				t.Errorf("script name = %q, want invalid.py", got)
			}
			msg, recorded := attrValue(span, "monty.error_message")
			truncated, hasTruncated := attrValue(span, "monty.error_message_truncated")
			if tc.record {
				if !recorded || len(msg) != 4 || truncated != "true" {
					t.Errorf("expected capped message and truncation flag, got %q and %q", msg, truncated)
				}
			} else if recorded || hasTruncated {
				t.Error("compile error message or truncation flag was recorded by default")
			}
		})
	}
}

func TestCompileTypingErrorTelemetry(t *testing.T) {
	handler, recorder := newTestHandler()
	_, err := monty.New("x: int = 'not an int'", monty.CompileOptions{
		TypeCheck: true,
		Telemetry: handler,
	})
	var typing *monty.TypingError
	if !errors.As(err, &typing) {
		t.Fatalf("compile error = %v, want TypingError", err)
	}
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "monty.compile" {
		t.Fatalf("expected one monty.compile span, got %v", spans)
	}
	if got, _ := attrValue(spans[0], "monty.exception_type"); got != "TypingError" {
		t.Errorf("exception type = %q, want TypingError", got)
	}
}

func TestSuspensionLimitTelemetry(t *testing.T) {
	runner, err := monty.New("ext() + ext()", monty.CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}

	handler, recorder := newTestHandler()
	_, err = runner.Run(t.Context(), monty.RunOptions{
		Limits:    &monty.ResourceLimits{MaxSuspensions: 1},
		Telemetry: handler,
		Functions: map[string]monty.ExternalFunction{
			"ext": func(context.Context, monty.Call) (monty.Result, error) {
				return monty.Return(monty.Int(1)), nil
			},
		},
	})
	if !errors.Is(err, monty.ErrSuspensionLimit) {
		t.Fatalf("Run returned %v, want ErrSuspensionLimit", err)
	}
	span := findSpan(recorder.Ended(), "monty.run")
	if span == nil {
		t.Fatal("missing monty.run span")
	}
	if got, _ := attrValue(span, "monty.resource_limit"); got != "suspensions" {
		t.Errorf("monty.resource_limit = %q, want suspensions", got)
	}
}
