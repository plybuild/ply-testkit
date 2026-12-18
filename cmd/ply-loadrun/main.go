// Command ply-loadrun repeats a go test invocation under a fixed CPU load.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	workers       = 8
	runsPerWorker = 15
	testProcs     = 1
)

func main() {
	runtime.GOMAXPROCS(spinnerCount() + 1)
	if err := run(os.Args[1:], os.Stdout, spin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func spinnerCount() int { return max(1, runtime.NumCPU()/2) }

func spin(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
	}
}

func loadAverage() ([3]float64, error) {
	cmd := exec.Command("uptime")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	data, err := cmd.Output()
	if err != nil {
		return [3]float64{}, fmt.Errorf("uptime: %w", err)
	}
	return parseLoad(string(data))
}

func parseLoad(output string) ([3]float64, error) {
	var load [3]float64
	_, tail, ok := strings.Cut(output, "load average")
	_, values, colon := strings.Cut(tail, ":")
	fields := strings.Fields(strings.ReplaceAll(values, ",", " "))
	if !ok || !colon || len(fields) != len(load) {
		return load, fmt.Errorf("unexpected uptime output %q", strings.TrimSpace(output))
	}
	for i, field := range fields {
		value, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return load, fmt.Errorf("reading load average: %w", err)
		}
		load[i] = value
	}
	return load, nil
}

func run(args []string, out io.Writer, spinner func(<-chan struct{})) error {
	if len(args) == 0 || args[0] != "--" {
		return fmt.Errorf("usage: ply-loadrun -- [go test arguments]")
	}
	version, err := exec.Command("go", "version").Output()
	if err != nil {
		return fmt.Errorf("go version: %w", err)
	}
	before, err := loadAverage()
	if err != nil {
		return err
	}
	started := time.Now()
	fmt.Fprintf(out, "%s NumCPU=%d args=%q\n", strings.TrimSpace(string(version)), runtime.NumCPU(), args[1:])
	fmt.Fprintf(out, "spinners=%d GOMAXPROCS=%d workers=%d runs/worker=%d\nload before (1m 5m 15m): %v\n", spinnerCount(), testProcs, workers, runsPerWorker, before)
	stop := make(chan struct{})
	var spinning sync.WaitGroup
	for range spinnerCount() {
		spinning.Go(func() { spinner(stop) })
	}

	type result struct {
		output []byte
		err    error
	}
	results := make(chan result, workers)
	argv := append([]string{"test", "-count=1"}, args[1:]...)
	for range workers {
		go func() {
			for range runsPerWorker {
				cmd := exec.Command("go", argv...)
				cmd.Env = append(os.Environ(), fmt.Sprintf("GOMAXPROCS=%d", testProcs))
				output, err := cmd.CombinedOutput()
				results <- result{output, err}
			}
		}()
	}

	const total = workers * runsPerWorker
	passed := 0
	for n := range total {
		run := <-results
		if run.err == nil {
			passed++
		} else {
			fmt.Fprintf(out, "failure at completion %d: %v\n%s\n", n+1, run.err, run.output)
		}
	}
	close(stop)
	spinning.Wait()
	after, err := loadAverage()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d/%d passed duration=%s\nload after (1m 5m 15m): %v\n", passed, total, time.Since(started), after)
	if passed != total {
		return fmt.Errorf("%d test runs failed", total-passed)
	}
	return nil
}
