# Test isolation

Use `IsolateMain(m.Run)` in `TestMain` for a suite-wide home and temp root. Call `Isolate(t)` before `t.TempDir()` in a serial test. It supplies a fresh home, clears inherited Git variables and sets the parent of the physical temp root as Git's discovery ceiling. Go keeps its original cache, paths and environment file. Go telemetry is disabled in the temporary home. XDG directories live under the new home and Git ignores system configuration. Tests that commit set their own Git author and committer identity. Create fixtures beneath the returned directory.

The suite owns a private directory directly under the physical caller temp directory. It uses the shortest available name, normally one byte. Both temp variables point there, and Git discovery stops at its parent. Parallel tests share the suite home and can use `t.TempDir()` for separate fixtures. A serial test can call `Isolate(t)` for a fresh home within the suite.

For package-specific setup, pass a callback that configures the isolated environment and returns `m.Run()`. A reexecuted test binary must inherit the isolation environment to borrow the active directory and run its own callback there. Dispatch helpers that supply their own environment before calling `IsolateMain` in `TestMain`. The [fake executable example](../README.md#fakecmd) shows the order for `Dispatch`, `RejectReexec` and `IsolateMain`.

Wait for children before the owner callback returns. A child left running can write into the next suite's directory because the next suite often gets the same path. Call `os.Exit` in the outer `TestMain` after cleanup. If a test panic, timeout or interruption terminates the process before cleanup, the directory remains. Later suites skip that directory.

## Git fixtures

Each command uses a private Git environment with `LC_ALL=C` for English diagnostics. `Init` creates `.git` from an empty template. Fixtures that use `.git/info` or `.git/hooks` create those directories themselves. The physical parent of the supplied directory is Git's discovery ceiling. To run from a subdirectory of a fixture, pass the repository root and use Git's `-C` option. A zero commit time uses January 1, 2000 at midnight UTC. A supplied time retains its offset at second precision. Git's usual staging and amend rules apply.
