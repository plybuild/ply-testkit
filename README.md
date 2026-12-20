# ply-testkit

Helpers for Go tests that start real processes, Git repositories, Unix sockets and fake executables on macOS.

ply-testkit is made by [Codify Consulting AS](https://codify-consulting.no).
The code is written with AI agents (Claude and Codex) under human direction and review.

## Install

Requires Go 1.26. macOS is the supported platform.

```sh
go get github.com/plybuild/ply-testkit/wait
```

- [Test isolation and Git fixtures](docs/isolation.md)
- [Process groups and fake executables](docs/processes.md)
- [Reproducing failures with ply-loadrun](docs/load-testing.md)

## Examples

Use `testing/synctest` for in-process logic, timers and retries. Tests that exercise
real processes or networks are timing tests. Use a `budget.Budget` when a
response has a latency requirement.

The short examples use the package named in the heading inside a Go test.
Add the package you need to your module in the same way as `wait`.

### wait

Poll for readiness and return an observation on every call so the timeout
message can describe what the test saw. Use `wait.File(t, path, limit)` to read
the contents of a file published by atomic rename.

```go
wait.Until(t, "worker ready", time.Second, func() (bool, string) {
	select {
	case <-ready:
		return true, "ready"
	default:
		return false, "pending"
	}
})
```

### budget

Use one budget per class of requests. Put setup before the measurement and read
the full response inside the callback. Use `Observe` to record a duration you
measured, such as the time to the first response header. At cleanup, the budget
logs each scenario's count and longest duration and fails scenarios over the
limit. Run `go test ./...` to check the budget. Under `-race`, the callback and
its content checks still run.

```go
b := budget.New(t, time.Second)
b.Measure("fetch manifest", fetchManifest)
```

### process

Start a command as the leader of a process group. `Start` reaps the leader and
cleans up the group when the test ends.

```go
cmd := exec.Command("true")
group := process.Start(t, cmd)
if state := group.Wait(10 * time.Second); !state.Success() {
	t.Fatalf("command exited: %s", state)
}
```

### gittest

```go
package example_test

import (
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/gittest"
)

func TestFixtureCommit(t *testing.T) {
	dir := t.TempDir()
	gittest.Init(t, dir, "main")
	oid := gittest.Commit(t, dir, time.Time{}, "--allow-empty", "-m", "fixture")
	if head := gittest.Run(t, dir, "rev-parse", "HEAD"); head != oid {
		t.Fatalf("HEAD = %s, want %s", head, oid)
	}
}
```

### fakecmd

```go
package example_test

import (
	"os"
	"os/exec"
	"slices"
	"testing"

	"github.com/plybuild/ply-testkit/fakecmd"
	"github.com/plybuild/ply-testkit/process"
	"github.com/plybuild/ply-testkit/testenv"
)

func TestMain(m *testing.M) {
	fakecmd.Dispatch()
	process.RejectReexec("serve")
	os.Exit(testenv.IsolateMain(m.Run))
}

func TestCommandReply(t *testing.T) {
	fake := fakecmd.New(t, fakecmd.Reply{Stdout: []byte("ready")})
	out, err := exec.Command(fake.Path(), "serve").Output()
	if err != nil || string(out) != "ready" {
		t.Fatalf("reply %q, error %v", out, err)
	}
	calls := fake.Calls()
	if len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"serve"}) {
		t.Fatalf("calls %v", calls)
	}
}
```

### testenv

`IsolateMain` runs the `go` command, so `go` must be on `PATH`, also when
you run a prebuilt test binary.

```go
package example_test

import (
	"os"
	"testing"

	"github.com/plybuild/ply-testkit/testenv"
)

func TestMain(m *testing.M) {
	os.Exit(testenv.IsolateMain(m.Run))
}
```

### socket

Pass the longest relative socket path that the test or program will create.
`Dir` fails the test if the path would exceed the Unix socket address limit.

```go
path := filepath.Join(socket.Dir(t, "s"), "s")
```

### calllog

Record calls and read back a separate slice in arrival order.

```go
var log calllog.Log[string]
log.Add("first")
log.Add("second")
calls := log.Calls()
```

## Development

Run this module's tests with a `TMPDIR` whose physical path is at most 75 bytes.

```sh
go vet ./...
go test -race -timeout=5m ./...
```

## Contributing

Issues are welcome; pull requests by agreement.

## License

Apache-2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE).
