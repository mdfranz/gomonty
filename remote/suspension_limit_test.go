package remote_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	monty "github.com/mdfranz/gomonty"
	"github.com/mdfranz/gomonty/remote"
	"github.com/mdfranz/gomonty/remote/internal/fakeworker"
	montyv1 "github.com/mdfranz/gomonty/remote/internal/montyv1"
)

// callingWorker runs a feed whose code is a number by calling ext that many
// times. A negative number sleeps instead, which the backend answers itself.
func callingWorker(s *fakeworker.Stream) {
	left, sleeping := 0, false
	next := func() {
		switch {
		case left == 0:
			s.Send(fakeworker.Complete(0, fakeworker.Int(1)))
			return
		case sleeping:
			s.Send(fakeworker.OS(1, &montyv1.OsCall{Call: &montyv1.OsCall_Sleep_{Sleep: &montyv1.OsCall_Sleep{}}}))
		default:
			s.Send(fakeworker.CallsHost("ext"))
		}
		left--
	}
	for {
		req := s.Recv()
		if req == nil {
			return
		}
		switch k := req.GetKind().(type) {
		case *montyv1.ClientRequest_Configure, *montyv1.ClientRequest_Reset_:
			s.Send(fakeworker.Ok())
		case *montyv1.ClientRequest_Feed:
			n, _ := strconv.Atoi(k.Feed.GetCode())
			left, sleeping = max(n, -n), n < 0
			next()
		case *montyv1.ClientRequest_ResumeCall:
			next()
		case *montyv1.ClientRequest_AbortFeed:
			exc := k.AbortFeed.GetException()
			s.Send(fakeworker.Raised(exc.GetExcType(), exc.GetMessage()))
		case *montyv1.ClientRequest_Dump:
			s.Send(fakeworker.Dumped([]byte("state")))
		}
	}
}

func TestSuspensionLimit(t *testing.T) {
	ctx := context.Background()
	conn := fakeworker.Start(t, callingWorker)
	backend := remote.NewBackend(remote.NewGRPCTransport(conn, token))
	opts := monty.ReplOptions{Backend: backend, Limits: &monty.ResourceLimits{MaxSuspensions: 3}}
	repl, err := monty.NewRepl(opts)
	if err != nil {
		t.Fatalf("NewRepl: %v", err)
	}
	calls := 0
	feedOpts := monty.FeedOptions{Functions: map[string]monty.ExternalFunction{
		"ext": func(context.Context, monty.Call) (monty.Result, error) {
			calls++
			return monty.Return(monty.None()), nil
		},
	}}
	ok := func(r *monty.Repl, code string) {
		t.Helper()
		got, err := feed(t, r, code, feedOpts)
		wantInt(t, got, err, 1)
	}
	over := func(r *monty.Repl, code string) {
		t.Helper()
		_, err := feed(t, r, code, feedOpts)
		if err == nil || !strings.Contains(err.Error(), "suspension limit 3 exceeded") {
			t.Fatalf("feed %s err = %v, want the suspension limit", code, err)
		}
	}

	ok(repl, "2")
	dump, err := repl.Dump()
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	// The count carries across feeds: the third call runs, the fourth does not.
	over(repl, "2")
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	ok(repl, "0")

	if err := repl.Reset(ctx); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	ok(repl, "3")

	// Sleeps the backend answers itself count too.
	if err := repl.Reset(ctx); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	over(repl, "-4")

	// A restored session keeps the two suspensions it was dumped with.
	restored, err := monty.LoadRepl(dump, opts)
	if err != nil {
		t.Fatalf("LoadRepl: %v", err)
	}
	over(restored, "2")
}

func TestSnapshotAbort(t *testing.T) {
	ctx := context.Background()
	repl := newRepl(t, callingWorker)
	progress, err := repl.FeedStart(ctx, "1", monty.FeedStartOptions{})
	if err != nil {
		t.Fatalf("FeedStart: %v", err)
	}
	snapshot, isCall := progress.(*monty.Snapshot)
	if !isCall {
		t.Fatalf("progress = %T, want *monty.Snapshot", progress)
	}
	message := "stopped by host"
	err = snapshot.Abort(ctx, monty.Exception{Type: "ValueError", Arg: &message})
	var python *remote.PythonError
	if !errors.As(err, &python) || !strings.Contains(err.Error(), message) {
		t.Fatalf("Abort err = %v, want the raised exception", err)
	}
	got, err := feed(t, repl, "0", monty.FeedOptions{})
	wantInt(t, got, err, 1)
}
