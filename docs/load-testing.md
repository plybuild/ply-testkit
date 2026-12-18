# Reproduce a failure under load

To install the command:

```sh
go install github.com/plybuild/ply-testkit/cmd/ply-loadrun@latest
```

From your own module, pass the packages and test flags after `--`. The command uses the version of this module in your `go.mod` and `go.sum` and needs no network when your tests have already downloaded it.

```sh
go run github.com/plybuild/ply-testkit/cmd/ply-loadrun -- ./...
```

To use a local checkout of this module instead, add it to a workspace and run the same command. Without a `go.work`, start with `go work init .`.

```sh
go work use /path/to/ply-testkit
go run github.com/plybuild/ply-testkit/cmd/ply-loadrun -- ./...
```

From the root of this module, run `go run ./cmd/ply-loadrun -- ./...`. Avoid `go run github.com/plybuild/ply-testkit/cmd/ply-loadrun@<version>` without network: Go looks up the checksum database even when the module is in the cache.

The command runs one CPU spinner per two logical CPUs (at least one) and eight concurrent workers. Each worker starts 15 `go test -count=1` commands with `GOMAXPROCS=1`. The result includes the number of passing invocations out of 120, CPU count, Go version, test arguments, elapsed time and the one-, five- and fifteen-minute load averages from `uptime` before and after. Failed invocations print their output and give the command a nonzero exit status.
