# gomonty

A cgo-free Go binding for [Monty](https://github.com/pydantic/monty), the sandboxed Python interpreter from Pydantic written in Rust. Run untrusted or model-generated Python from Go, with the host in control of every file, function and resource the code can touch.

- Go module: `github.com/mdfranz/gomonty` (package `monty`)
- API docs: https://pkg.go.dev/github.com/mdfranz/gomonty
- Status: experimental

## Origin and maintenance

gomonty was created by Eric Hauser as [ewhauser/gomonty](https://github.com/ewhauser/gomonty); all work through `v0.0.14` (March 2026) is theirs, including the purego loading, the Rust C ABI crate and the original Go API. The upstream repository's last commit is dated 2026-03-29.

I forked it on 2026-09-05 and have maintained this fork since. The motive was practical: [sparktea](./docs/case-study-sparktea.md), my Go chat TUI, wanted Monty-backed code mode on a current Monty release, and a fork gave me somewhere to carry fixes without waiting on upstream. Releases `v0.0.15` onward come from here, and the module path is now `github.com/mdfranz/gomonty`. As of 2026-10-03 this fork is 64 commits ahead of `ewhauser/gomonty` and has not merged anything back, so treat it as a divergent fork rather than a mirror.

Changes since the fork (releases `v0.0.15` to `v0.0.17`, plus the docs on the unreleased `docs/update-documentation` branch):

- **Newer Monty.** Refreshed the pinned upstream Monty several times, most recently to v1.6.0, and updated the wire format and Go types for the upstream changes (see [docs/UPSTREAM-REFRESH-PLAN.md](./docs/UPSTREAM-REFRESH-PLAN.md) and the `upstream-refresh` skill).
- **Complex numbers and host modules.** `Complex` carries Python `complex` values as `complex128`. `RunOptions.Modules` and `FeedOptions.Modules` let sandbox code `import` a module you define in Go, and `vfs.Handler` now serves `os.scandir`, `os.walk` and `Path.glob`.
- **Telemetry.** An opt-in `TelemetryHandler` API with a `log/slog` adapter, plus `otelmonty`, a separate module that exports OpenTelemetry traces.
- **`shmonty`.** An interactive REPL and script runner, with history, rewind, a telemetry pane and OTLP export. `shmonty --remote host:port` runs the REPL on a remote Monty worker over gRPC.
- **Fixes.** `Value.String()` now renders containers, and `print()` results show `None` correctly.
- **CI and release.** `--locked` Rust builds, a faster `verify` workflow that runs when a PR is opened, optional musl CI, and a release flow that publishes the committed release tree.
- **Docs.** Architecture, Monty context, a Go + Rust implementation guide and a learning path under [`docs/`](./docs).

**Breaking changes from `v0.0.14`**, both driven by upstream Monty:

- `Dataclass`, `DataclassValue` and `Value.Dataclass()` were replaced by `ClassInstance` and its constructors.
- `ResourceLimits.MaxAllocations` was removed, and `MaxRecursionDepth` and `MaxSuspensions` were added.

Since v1.2.0, a Python `import` of a name Monty does not provide reaches your `OS` handler as an `OSImport` call. `RunOptions.Modules` and `vfs.Handler` answer it (with `ModuleNotFoundError` when nothing matches), but a custom `OSHandler` that raises on unknown functions will now break `try: import x` code. Return `ModuleNotFoundError` for `OSImport` and an empty dict for `OSImportStubs`.

Dumps are not portable across releases that change the pinned Monty. Every dump starts with a small gomonty header (magic, header version, pinned Monty revision), and `LoadRunner`, `LoadSnapshot` and `LoadReplSnapshot` return `ErrIncompatibleDump` for dumps that lack the header (including those written before it was added) or were written against a different pin. Load a dump with the same release that wrote it, and re-create a runner from source after upgrading.

`LoadRepl` restores an idle REPL from `Repl.Dump` (globals and function definitions come back; pass host callbacks again with each `FeedRun`), and `Repl.Reset` empties a REPL in place. A dump is only loadable by the kind of backend that wrote it: a native dump cannot be loaded by a remote worker, or the other way round.

To trace compilation failures under a parent span, use `monty.NewWithContext(ctx, code, monty.CompileOptions{Telemetry: handler})`. The OpenTelemetry handler emits a `monty.compile` span only on failure. Both it and `SlogHandler` report the error type by default. Set `TelemetryOptions.RecordCompileErrors` on the compile options to include the size-limited message, which may contain source text.

**Unreleased telemetry change:** Python `print()` output is now excluded from telemetry by default. Set `TelemetryOptions{RecordPrint: true}` to keep print events in `SlogHandler` or `otelmonty`. Captured telemetry chunks are capped by `MaxAttributeBytes` (4096 bytes by default) at a UTF-8 boundary; ordinary `RunOptions.Print` and `FeedOptions.Print` callbacks still receive the full output.

I know of no other breaking changes. The module path differs from the original (`github.com/ewhauser/gomonty`), so switching between the two means changing import paths.

## Install

```bash
go get github.com/mdfranz/gomonty@latest
```

Requires Go 1.27.4+ and `CGO_ENABLED=0`. Tagged versions ship the native shared libraries for darwin/arm64, linux/amd64, linux/arm64 and windows/amd64. On Alpine or other musl Linux, build with `-tags musl`.

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"

	monty "github.com/mdfranz/gomonty"
)

func main() {
	runner, err := monty.New("40 + 2", monty.CompileOptions{ScriptName: "example.py"})
	if err != nil {
		log.Fatal(err)
	}

	value, err := runner.Run(context.Background(), monty.RunOptions{})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(value.Raw()) // 42
}
```

Run it from a checkout with `cd examples && CGO_ENABLED=0 go run ./cmd/example`. If you are using a branch or unreleased commit, build the native library for your platform first (see [docs/contributing.md](./docs/contributing.md)).

## Core features

| Feature | What it gives you | Where to look |
| --- | --- | --- |
| External functions | Python code calls Go functions you register; execution pauses while Go runs. | `RunOptions.Functions`, [`go/README.md`](./go/README.md) |
| Host modules | `import name` in the sandbox resolves to a Go-defined `Module`; unknown imports still raise `ModuleNotFoundError`. | `RunOptions.Modules`, `Module` |
| Virtual filesystem | `pathlib` and `os.getenv` use a Go-owned filesystem and environment: memory, a confined disk mount with policies, or an in-memory edit overlay. | [`vfs/`](./vfs), [policies and overlays](./vfs/README.md) |
| Async results | Host calls can return `Pending(waiter)` and resolve later. | `Pending`, `FutureSnapshot` |
| Pause/resume | Step through execution with `Start`, and serialize snapshots with `Dump`/`Load*`. | `Runner.Start`, `Snapshot` |
| REPL | Feed successive snippets into one persistent interpreter. | `NewRepl`, `Repl.FeedRun` |
| Type checking | Check code against stubs before running it. | `Runner.TypeCheck`, `CompileOptions.TypeCheck` |
| Resource limits | Bound duration, per-allocation memory in-process (or total heap on `remote` workers with `monty-alloc`), GC interval, recursion depth, and host-call suspension count (`MaxSuspensions`). | `ResourceLimits` |
| Telemetry | Opt-in structured logs or OpenTelemetry spans for runs, callbacks and waits. | `SlogHandler`, [`otelmonty/`](./otelmonty) |
| Remote workers | Run REPL sessions on an out-of-process `monty.v1.MontySession` gRPC worker with host callbacks, VFS, limits, snapshots, and W3C `traceparent` propagation. | [`remote/`](./remote), [docs/remote.md](./docs/remote.md) |
| `shmonty` | Interactive terminal REPL and script runner built on the library. `--remote host:port` runs the REPL on a remote worker. | [`cmd/shmonty/`](./cmd/shmonty) |

## What gomonty adds on top of upstream

Upstream Monty is a Rust library. gomonty is the Go layer around it:

- **No cgo.** The native library is embedded, extracted to the user cache directory and loaded at runtime with [purego](https://github.com/ebitengine/purego), so Go cross-compilation and `CGO_ENABLED=0` keep working.
- **A C ABI and MessagePack wire format** (`crates/monty-go-ffi`) that map upstream values, errors and snapshots to idiomatic Go types.
- **Go-native host integration:** typed external-function callbacks, a pluggable `vfs.FileSystem`, and `print()` capture.
- **Observability:** a telemetry interface with a `log/slog` handler, plus a separate `otelmonty` module that exports OpenTelemetry traces to any OTLP backend.
- **Tooling:** the `shmonty` REPL, fuzz targets, benchmarks against raw Monty, and release and upstream-refresh automation.

## Learn more

- [docs/architecture.md](./docs/architecture.md): how the Go, wire, FFI and Rust layers fit together
- [docs/GO-RUST-GUIDE.md](./docs/GO-RUST-GUIDE.md): the Go and Rust sides of the implementation, concept by concept
- [docs/monty-context.md](./docs/monty-context.md): what Monty is and how gomonty relates to it
- [docs/learning-path.md](./docs/learning-path.md): staged exercises for building Go tools around Monty
- [docs/case-study-sparktea.md](./docs/case-study-sparktea.md): a real consumer
- [`go/README.md`](./go/README.md): detailed API guide (values, errors, async, pause/resume)
- [docs/remote.md](./docs/remote.md): connecting to remote Monty workers over gRPC, authentication, limits, error types, and distributed tracing
- [docs/ci.md](./docs/ci.md): CI and release workflows
- [docs/contributing.md](./docs/contributing.md): building, testing, benchmarks, fuzzing, upstream overrides
- [docs/UPSTREAM-REFRESH-PLAN.md](./docs/UPSTREAM-REFRESH-PLAN.md): record of a completed upstream bump
- [`RELEASING.md`](./RELEASING.md): release flow and bumping the upstream pin
- [`gomonty-olly.md`](./gomonty-olly.md): telemetry design
