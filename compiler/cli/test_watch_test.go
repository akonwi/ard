package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWatchArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"single watch", []string{"--watch", "abc"}, true},
		{"filter consumes watch", []string{"--filter", "--watch"}, false},
		{"filter consumes a flag", []string{"--filter", "--race", "--watch"}, true},
		{"watch follows filter value", []string{"--filter", "--watch", "--watch"}, true},
		{"no watch", []string{"--race"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TestWatchRequested(tc.args); got != tc.want {
				t.Fatalf("watch requested = %v, want %v", got, tc.want)
			}
		})
	}
	root := t.TempDir()
	watch, err := OpenTestWatch([]string{"--watch", root, "--filter", "--watch", "--race", "--fail-fast", "--no-source-map", "--cc", "zig cc", "--cxx", "zig c++"})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	if got := watch.Update(); got != (TestWatchUpdate{Filter: "--watch"}) {
		t.Fatalf("before Start: %+v", got)
	}
	want := []string{"test", root, "--fail-fast", "--race", "--no-source-map", "--cc", "zig cc", "--cxx", "zig c++", "--filter", "--watch"}
	if got := testWatchChildArgs(watch.args, "--watch"); !reflect.DeepEqual(got, want) {
		t.Fatalf("child args = %q, want %q", got, want)
	}
	if got := testWatchChildArgs(watch.args, ""); !reflect.DeepEqual(got, want[:9]) {
		t.Fatalf("cleared filter child args = %q", got)
	}
	for _, args := range [][]string{{"--watch", "--bogus"}, {"--watch", "--filter"}, {"--watch", filepath.Join(root, "missing")}} {
		if watch, err := OpenTestWatch(args); err == nil {
			watch.Close()
			t.Errorf("unexpected success for %q", args)
		}
	}
}

func TestWatchSnapshot(t *testing.T) {
	// testWatchRoot reports the physical path, and a temporary directory may
	// be reached through a symlink, as /var is on macOS.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ard.toml", "ard.lock", "go.mod", "go.sum", "ui/one.ard", "ffi/helpers.go", "ard-out/output.go", ".git/config.go", "nested/ard.toml", "nested/main.ard", "notes.md"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gotRoot, err := testWatchRoot(filepath.Join(root, "ui", "one.ard"))
	if err != nil || gotRoot != root {
		t.Fatalf("watch root = %s, %v; want %s", gotRoot, err, root)
	}
	files := testWatchSnapshot(t.Context(), root)
	for _, name := range []string{"ard.toml", "ard.lock", "go.mod", "go.sum", "ui/one.ard", "ffi/helpers.go"} {
		if _, ok := files[filepath.Join(root, name)]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	if len(files) != 6 {
		t.Fatalf("unexpected files: %v", files)
	}
	if err := os.Remove(filepath.Join(root, "ui", "one.ard")); err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(files, testWatchSnapshot(t.Context(), root)) {
		t.Fatal("deletion did not change snapshot")
	}
}

func TestWatchCloseReapsRunWhileSnapshotIsBlocked(t *testing.T) {
	watch, err := OpenTestWatch([]string{"--watch", t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	scanning := make(chan struct{})
	release := make(chan struct{})
	defer func() { close(release); watch.Close() }()
	scans := 0
	watch.snapshot = func(context.Context, string) map[string]testWatchStamp {
		scans++
		if scans == 1 {
			return nil
		}
		close(scanning)
		<-release
		return nil
	}
	running := make(chan struct{})
	reaped := make(chan struct{})
	watch.run = func(ctx context.Context, _ string) (string, int) {
		close(running)
		<-ctx.Done()
		close(reaped)
		return "", 1
	}
	wait := func(done <-chan struct{}, step string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", step)
		}
	}
	watch.Start()
	closed := make(chan struct{})
	wait(running, "test run to start after baseline")
	wait(scanning, "poll snapshot to start during run")
	go func() { watch.Close(); close(closed) }()
	wait(closed, "watch to close during snapshot")
	select {
	case <-reaped:
	default:
		t.Fatal("close did not wait for child")
	}
}

func TestWatchOutput(t *testing.T) {
	var output testWatchOutput
	_, _ = output.Write([]byte(strings.Repeat("x", testWatchOutputLimit*2)))
	_, _ = output.Write([]byte("\r\n\x1b[31m\a\x00\t\u009b\u202e\xffsnow 雪\n"))
	got := output.String()
	if !strings.HasPrefix(got, "[earlier output omitted]\n") || !strings.HasSuffix(got, "\n\\x1b[31m\\x07\\x00    \\u009b\\u202e�snow 雪\n") {
		t.Fatalf("unexpected output edges: prefix = %q, tail = %q", got[:min(32, len(got))], got[max(0, len(got)-65):])
	}
	if len(got) > testWatchOutputLimit*4 || strings.ContainsAny(got, "\x1b\a\x00\t\r\u009b\u202e") {
		t.Fatal("unsafe or unbounded output")
	}
}

func TestWatchCoalescesReruns(t *testing.T) {
	watch, err := OpenTestWatch([]string{"--watch", t.TempDir(), "--filter", "one"})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	runs := make(chan string, 4)
	complete := make(chan struct{})
	watch.run = func(ctx context.Context, filter string) (string, int) {
		runs <- filter
		select {
		case <-complete:
			return filter, 7
		case <-ctx.Done():
			return "", 1
		}
	}
	next := func(want string) {
		t.Helper()
		select {
		case got := <-runs:
			if got != want {
				t.Fatalf("run filter = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no run for %q", want)
		}
	}
	watch.Start()
	watch.Start()
	next("one")
	watch.Rerun("two")
	watch.Rerun("")
	select {
	case filter := <-runs:
		t.Fatalf("overlapping run: %q", filter)
	default:
	}
	complete <- struct{}{}
	next("")
	if got := watch.Update(); got != (TestWatchUpdate{Revision: 3, Completed: 1, Running: true, Code: 7}) {
		t.Fatalf("during second run: %+v", got)
	}
	watch.Close()
	watch.Start()
	watch.Rerun("third")
}

func TestWatchDrainsCompletionsInOrder(t *testing.T) {
	watch, err := OpenTestWatch([]string{"--watch", t.TempDir(), "--filter", "first"})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	watch.run = func(_ context.Context, filter string) (string, int) {
		if filter == "first" {
			return filter, 0
		}
		return filter, 7
	}
	wait := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for watch.Update().Completed < n {
			if time.Now().After(deadline) {
				t.Fatalf("waiting for completion %d: %+v", n, watch.Update())
			}
			time.Sleep(time.Millisecond)
		}
	}
	watch.Start()
	wait(1)
	watch.Rerun("second")
	wait(2)
	want := []TestWatchCompletion{{Number: 1, Output: "first"}, {Number: 2, Output: "second", Code: 7}}
	if got := watch.Drain(); !reflect.DeepEqual(got, want) {
		t.Fatalf("drained %+v, want %+v", got, want)
	}
	if got := watch.Drain(); len(got) != 0 {
		t.Fatalf("drained twice: %+v", got)
	}
	if got := watch.Update(); got.Completed != 2 || got.Code != 7 {
		t.Fatalf("drained latest status: %+v", got)
	}

	for i := 1; i <= testWatchCompletionLimit+2; i++ {
		watch.Rerun("overflow")
		wait(i + 2)
	}
	got := watch.Drain()
	if len(got) != testWatchCompletionLimit {
		t.Fatalf("drained %d entries, want %d", len(got), testWatchCompletionLimit)
	}
	for i, completion := range got {
		want := TestWatchCompletion{Number: i + 5, Output: "overflow", Code: 7}
		if i == 0 {
			want.Omitted = 2
		}
		if completion != want {
			t.Fatalf("overflow entry = %+v, want %+v", completion, want)
		}
	}
	watch.Rerun("last")
	wait(testWatchCompletionLimit + 5)
	want = []TestWatchCompletion{{Number: testWatchCompletionLimit + 5, Output: "last", Code: 7}}
	if got := watch.Drain(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after overflow: drained %+v, want %+v", got, want)
	}
}
