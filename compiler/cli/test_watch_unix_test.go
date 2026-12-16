//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWatchChildAndPolling(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ARD_CPU_PROFILE", "parent-profile")
	t.Setenv("CI", "parent-ci")
	t.Setenv("NO_COLOR", "parent-no-color")
	input := filepath.Join(root, "test.ard")
	writeWatchFile(t, input, "original")
	watch, err := OpenTestWatch([]string{input, "--watch", "--filter", "initial"})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	watch.executable = filepath.Join(root, "child")
	writeWatchFile(t, watch.executable, `#!/bin/sh
[ "$1" = test ] && [ "$3" = --filter ] || exit 99
if read -r line; then exit 98; fi
printf 'profile=%s ci=%s no_color=%s filter=%s\n' "$ARD_CPU_PROFILE" "$CI" "$NO_COLOR" "$4"
cat "$2" >&2
exit 7
`)
	watch.Start()
	assert := func(want int, source string) {
		t.Helper()
		got := waitWatchState(t, watch, func(u TestWatchUpdate) bool { return u.Completed >= want })
		if got.Running || got.Code != 7 || got.Completed != want || got.Revision != want*2 {
			t.Fatalf("unexpected state: %+v", got)
		}
		wantCompletion := TestWatchCompletion{Number: want, Output: "profile= ci=1 no_color=1 filter=initial\n" + source, Code: 7}
		if batch := watch.Drain(); len(batch) != 1 || batch[0] != wantCompletion {
			t.Fatalf("unexpected completions: %+v", batch)
		}
	}
	assert(1, "original")
	writeWatchFile(t, input, "changed length")
	assert(2, "changed length")
	if os.Getenv("ARD_CPU_PROFILE") != "parent-profile" || os.Getenv("CI") != "parent-ci" || os.Getenv("NO_COLOR") != "parent-no-color" {
		t.Fatal("run changed parent environment")
	}
}

func TestWatchCloseKillsProcessGroup(t *testing.T) {
	root := t.TempDir()
	watch, err := OpenTestWatch([]string{"--watch", root})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	t.Setenv("WATCH_FIXTURE_DIR", root)
	watch.executable = filepath.Join(root, "child")
	writeWatchFile(t, watch.executable, `#!/bin/sh
(sleep 1; touch "$WATCH_FIXTURE_DIR/leaked") &
printf '%s\n' "$!" > "$WATCH_FIXTURE_DIR/started"
exit 0
`)
	watch.Start()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if started, err := os.ReadFile(filepath.Join(root, "started")); err == nil && strings.TrimSpace(string(started)) != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	closed := make(chan struct{})
	go func() { watch.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	if watch.Update().Running {
		t.Fatal("run still active after Close")
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "leaked")); !os.IsNotExist(err) {
		t.Fatalf("descendant survived: %v", err)
	}
}

func writeWatchFile(t *testing.T, path, source string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(source), 0o700); err != nil {
		t.Fatal(err)
	}
}

func waitWatchState(t *testing.T, watch *TestWatch, done func(TestWatchUpdate) bool) TestWatchUpdate {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := watch.Update()
		if done(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("watch did not reach expected state: %+v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
