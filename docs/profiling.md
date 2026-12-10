# Profiling terva

How to measure where the harness spends CPU and memory, chiefly the
interactive TUI, whose render loop is the usual suspect when terva pegs a
core while streaming. For what that loop actually does, see
[tui.md](tui.md); this doc is the tooling around it.

## TL;DR

```bash
just install-dev                                   # non-stripped, terva_pprof tag, into GOBIN
TERVA_PPROF=localhost:6060 terva                   # start with the endpoint live
# in another shell, while it's busy:
go tool pprof -http=: "$(command -v terva)" 'http://localhost:6060/debug/pprof/profile?seconds=25'
```

## The profiling build

The `net/http/pprof` endpoint is **off in every shipped build**. It
compiles in only under the `terva_pprof` build tag, and even then stays
dormant until you set the `TERVA_PPROF` environment variable. This is
deliberate: a heap or goroutine dump can expose in-memory secrets
(`auth.json`-class credentials) to anyone who can reach the port, the
same exposure `procenv.Harden()` guards against by disabling core dumps.

`just install-dev` is the one build that opts in. Compared to
`just install` it:

- adds `-tags terva_pprof` (links the `/debug/pprof/*` handlers),
- drops `-s -w` and `-trimpath` (keeps symbols and source paths, so
  profilers resolve function names and `list` can show source),
- keeps optimizations on (unlike `just debug`, which adds `-N -l` for
  breakpoints and would distort a CPU profile),
- stamps the version as `0.0.0-debug` so `terva --version` tells the dev
  binary apart from a release install.

The implementation is two tag-gated files: `cmd/terva/pprof.go`
(`//go:build terva_pprof`, the real endpoint) and
`cmd/terva/pprof_stub.go` (`//go:build !terva_pprof`, a no-op
`maybeStartPprof`). `just ci` builds the tagged file so it can't break
silently.

The `terva_pprof` tag also defaults the streaming **redraw cap** to
uncapped (normal builds cap at 30fps), so a CPU profile reflects every
frame the loop would paint rather than a throttled subset, so any redundant
draw is then an optimization target. Set `TERVA_REDRAW_FPS` to impose a
cap in a profiling build, or to raise/disable it in a normal one (see
[tui.md](tui.md#redraw-rate)).

> Bind to **localhost only**. `TERVA_PPROF` takes a `host:port`; anything
> non-local exposes profiling data, and the secrets a heap dump may
> contain, to the network.

## Capturing a profile

Run terva with the endpoint live (it serves on a private goroutine and
writes nothing to the terminal, so it coexists with the TUI):

```bash
TERVA_PPROF=localhost:6060 terva
```

Then, from a second shell, while terva is in the state you want to
measure (e.g. mid-stream):

| What | Command |
|---|---|
| CPU (where time goes) | `go tool pprof -http=: "$(command -v terva)" 'http://localhost:6060/debug/pprof/profile?seconds=25'` |
| Heap / allocations | `go tool pprof -http=: "$(command -v terva)" 'http://localhost:6060/debug/pprof/allocs'` |
| Goroutine dump (find a spinning goroutine) | `curl -s localhost:6060/debug/pprof/goroutine?debug=2` |
| Execution trace (scheduler/GC churn) | `curl -o trace.out 'localhost:6060/debug/pprof/trace?seconds=5'` then `go tool trace trace.out` |

The CPU profile collects for its `seconds=` window, so start it and then
drive terva into the busy state so the window overlaps the spike. The
`-http=:` form opens an interactive flame graph in the browser; drop it
and use `top30` / `list <Func>` in the terminal instead.

## A slow start

A start that takes seconds before the first frame is a different capture.
The busy state is the boot itself, and it can end before you type a
command in a second shell. So start the capture first, and let it retry
until the endpoint answers:

```bash
# shell 1: retries until terva binds the port, then records 20 seconds
until curl -sf -o boot.pprof 'http://localhost:6060/debug/pprof/profile?seconds=20'; do sleep 0.1; done

# shell 2: the same start that is slow for you
TERVA_PPROF=localhost:6060 terva --resume --cwd ~/src/the-slow-project

# after shell 1 returns
go tool pprof -top "$(command -v terva)" boot.pprof
```

`main` calls `maybeStartPprof` in its first three lines, so the endpoint
is up before terva reads any state. Use the `just install-dev` build for
this, as for any profile.

To profile a start without a change to your own state, point
`TERVA_HOME` at a copy of the state directory. The copy holds
`auth.json`, so keep it on this machine and delete it afterwards.

On 2026-12-01 this capture found the cause of a slow start. 90% of boot
CPU was in `Swarm.Reload`, which reads the whole `events.jsonl` of each
sub-agent through `buildDetachedAgent` and `ReadEventLog`. One sub-agent
had a 2.47 GB log of `tool_progress` lines from one `bash` call. 51% of
the CPU was the decode of each line, and 31% was `isLikelyDoubleWrite`
re-encoding adjacent streaming events. Both of those costs are gone:
`readEvents` now reads only the timestamp of a `tool_progress` line and
folds a run of them into one event. The read of the whole file remains.
Look for `Swarm.Reload` and `session.DescribeSessions` near the top of a
boot profile. Both read whole files, so their cost grows with what terva
has written.

## The free GC probe

Before reaching for pprof, `GODEBUG=gctrace=1` costs nothing and directly
answers "is this garbage collection?", which is useful when CPU sawtooths
(spike, drop, spike) under load, the classic signature of a hot path
allocating faster than it needs to:

```bash
TERVA_PPROF=localhost:6060 GODEBUG=gctrace=1 terva 2>/tmp/terva-gctrace.log
```

Each GC cycle prints one line to the log (redirected so it doesn't
corrupt the TUI). Many cycles per second during streaming, with the
cumulative GC CPU percentage climbing into double digits, means the
redraw path is allocating too much, so go find it in the `allocs` profile.

## Zero-instrument sampling (macOS)

For a 60-second triage without the pprof endpoint, macOS `sample` stack-
samples a running process. It needs symbols, so point it at a
**non-stripped** binary (`just install-dev`, or `just build` is stripped,
so don't use a release install):

```bash
sample "$(pgrep -n terva)" 10 -file /tmp/terva.sample.txt
```

## Reading the result

Common hot spots in a TUI CPU profile and what they implicate:

- `github.com/alecthomas/chroma/...` (`Tokenise`, `Coalesce`):
  syntax-highlighting work. Static blocks are cached
  (`packages/tui/highlight.go`); a *growing* streaming block misses the
  cache every frame.
- `terva.sh/terva/packages/tui` view/layout functions: full-transcript
  re-render. The streaming pacer (`paintPaceInterval`, ~16ms) and the
  120ms animation ticker (`packages/agent/modes/interactive.go`) both
  drive redraws while a turn is busy; redraws are throttled to ~16ms.
- `runtime.mallocgc` + `runtime.gcBgMarkWorker` near the top: allocation
  churn feeding GC; corroborate with the `allocs` profile and the
  `gctrace` log above.

See [tui.md](tui.md) for the render loop these point into.

## Benchmarks

A small set of checked-in Go benchmarks guards the hot paths that scale with
session size. Run them before a release, or when touching the agent turn loop,
session scanning, or the replay tooling, and compare against your last numbers.

```bash
# Everything (each is fast; -benchmem reports allocations):
go test -run '^$' -bench . -benchmem ./packages/core/ ./packages/agent/replay/

# One path, more samples + a CPU/mem profile to dig into a regression:
go test -run '^$' -bench BenchmarkDeepSessionTurn -benchmem -count 6 \
  -cpuprofile /tmp/deep.cpu -memprofile /tmp/deep.mem ./packages/core/
go tool pprof -top /tmp/deep.cpu
```

What they cover:

- `BenchmarkDeepSessionTurn` (`packages/core`): one turn's critical path
  (assembling the provider request from the full history, the loop, appending
  the reply) on an already-deep (~1000-message) session, driven by a fake
  agent standing in for the model. This is the path that churned on long
  sessions; watch ns/op and allocs/op as a function of depth.
- `BenchmarkDescribeSessions` (`packages/core`): the session-listing scan (the
  `/sessions` picker and the startup scan) over many sessions on disk.
- `BenchmarkSynthesizeDeepSession` (`packages/agent/replay`): the replay
  tooling reconstructing a deep session into its ordered frame stream.

`go test -race ./...` (hence `just ci`) compiles the benchmarks but does not run
them: they can't bitrot silently, and they never slow the gate. There is no
committed baseline file, because benchmark numbers are only comparable on the same
host, so capture `-count 6` numbers on your machine and compare like-for-like.

Candidate additions as those surfaces grow: ctrlproto snapshot/event
serialization for long transcripts, swarm event-log replay, and grep/glob over
large trees.
