# Process groups and fake executables

## Process groups

`Start(t, cmd)` runs the command as leader of a new process group and returns a `*Group`. The library reaps the leader when it exits. `Wait(limit)` returns its exit state, as often as you call it, and `Exited()` reports without blocking whether it has exited. Do not call `cmd.Wait`. Use `exec.Command` for a process whose lifetime is managed by the test. `Start` rejects a non-nil `cmd.Cancel`. If you use `exec.CommandContext` with `Cancel` set to nil and a nonzero `WaitDelay`, os/exec can still kill the leader after the context is done and the delay expires. `Wait(limit)` bounds the test's wait. `Start` still reaps the leader and cleans up the process group.

Stdin, stdout and stderr must be nil or an `*os.File`, such as a file in `t.TempDir()` or an end of `os.Pipe`. Pipes from `cmd.StdoutPipe` and the other pipe methods close when the leader is reaped, so read output after the exit from a file or your own end of `os.Pipe`.

Cleanup kills the group and verifies it is gone. On macOS, the group is also killed if the test binary exits without running cleanup. A descendant that leaves the group with `setsid` is outside this cleanup. `WaitGone(t, pgid, limit)` waits, without signalling, until the group is gone.

In `TestMain`, call `RejectReexec("serve")` before `m.Run()` to reject that application command if the program starts its own test binary.

## Fake executables

`New(t, reply).Path()` is an executable with fixed stdout, stderr and exit
status. `Calls()` returns registrations in order, including each child's
arguments, working directory, PID and process group ID.

Call `Dispatch` before application-command guards in `TestMain`. Wait for the children you start before the test ends. Every invocation of a fixture records its call before writing the reply.

Every invocation runs the test binary. When `GORACE` is unset, the fixture sets
`GORACE=atexit_sleep_ms=0` for that invocation, so a test binary built with the
race detector exits without its one-second sleep. A `GORACE` the caller sets,
also an empty one, is kept.

Use `testenv.IsolateMain` to reuse identical launchers across tests and reduce startup costs in suites with many fixtures.

Other fixtures in the same process can share the file returned by `Path()`. Do not modify it. Create a separate file to test a non-executable command. You can symlink to `Path()`. Copying or hard-linking the executable to another directory breaks its association with the fixture.
