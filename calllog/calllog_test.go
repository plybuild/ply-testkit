package calllog

import (
	"slices"
	"sync"
	"testing"
)

func TestSnapshotsPreserveOrderAndOwnTheirSlice(t *testing.T) {
	var l Log[string]
	l.Add("first")
	l.Add("second")
	got := l.Calls()
	if !slices.Equal(got, []string{"first", "second"}) {
		t.Fatal(got)
	}
	got[0] = "changed"
	if l.Calls()[0] != "first" {
		t.Fatal("snapshot aliases log")
	}
}

func TestConcurrentCallsAreRecordedOnce(t *testing.T) {
	var l Log[int]
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			l.Add(i)
			_ = l.Calls()
		})
	}
	wg.Wait()
	got := l.Calls()
	slices.Sort(got)
	if len(got) != 100 {
		t.Fatalf("%d calls", len(got))
	}
	for i, n := range got {
		if i != n {
			t.Fatalf("calls[%d]=%d", i, n)
		}
	}
}
