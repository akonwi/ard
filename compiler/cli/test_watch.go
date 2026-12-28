package cli

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// testWatchSummaryEnv selects the summary style in the watch subprocess.
const testWatchSummaryEnv = "ARD_INTERNAL_BOXED_TEST_SUMMARY"

const testWatchInterval = 250 * time.Millisecond
const testWatchOutputLimit = 16 * 1024
const testWatchCompletionLimit = 8

// TestWatchUpdate is a comparable snapshot. Code refers to the most recent
// completion, including while a subsequent run is active. Filter is the
// requested filter, which can change before the next run starts.
type TestWatchUpdate struct {
	Revision  int
	Completed int
	Running   bool
	Code      int
	Filter    string
}

// TestWatchCompletion holds one completed run's terminal-safe output.
type TestWatchCompletion struct {
	Number int
	Output string
	// Code is the exit status of this run, not necessarily the latest run.
	Code int
	// Omitted counts older undrained completions lost to the queue limit.
	// Only the first completion in a drained batch can have a nonzero count.
	Omitted int
}

// TestWatch schedules one test process at a time. Requests arriving during a
// run coalesce into one pending run with the latest filter.
type TestWatch struct {
	args       testArgs
	root       string
	cwd        string
	executable string
	run        func(context.Context, string) (string, int)
	snapshot   func(context.Context, string) map[string]testWatchStamp

	mu          sync.Mutex
	update      TestWatchUpdate
	started     bool
	closed      bool
	pending     bool
	wake        chan struct{}
	done        chan struct{}
	cancel      context.CancelFunc
	completions []TestWatchCompletion
	omitted     int
}

// TestWatchRequested reports whether args (after "test") contain a watch flag.
// As in parseTestArgs, --filter consumes its next argument verbatim.
func TestWatchRequested(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--watch":
			return true
		case "--filter":
			i++
		}
	}
	return false
}

// OpenTestWatch validates arguments and resolves paths without starting a child
// or polling. Call Start only once the UI is ready.
func OpenTestWatch(args []string) (*TestWatch, error) {
	stripped := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--watch" {
			continue
		}
		stripped = append(stripped, args[i])
		if args[i] == "--filter" && i+1 < len(args) {
			i++
			stripped = append(stripped, args[i])
		}
	}
	parsed, err := parseTestArgs(stripped)
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	input := parsed.Input
	if input != "" && !filepath.IsAbs(input) {
		input = filepath.Join(cwd, input)
	}
	root, err := testWatchRoot(input)
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	watch := &TestWatch{
		args: parsed, root: root, cwd: cwd, executable: executable,
		update: TestWatchUpdate{Filter: parsed.Filter},
		wake:   make(chan struct{}, 1), done: make(chan struct{}),
	}
	watch.run = watch.runChild
	watch.snapshot = testWatchSnapshot
	return watch, nil
}

// Start requests the initial run and starts polling. Repeated calls do nothing.
func (w *TestWatch) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.closed {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.started = true
	go w.loop(ctx)
	go w.poll(ctx)
}

// Rerun selects a new filter (empty clears it) and requests a run.
func (w *TestWatch) Rerun(filter string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.update.Filter = filter
	w.requestRunLocked()
}

func (w *TestWatch) requestRunLocked() {
	w.pending = true
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Update returns the current state without waiting for a test process.
func (w *TestWatch) Update() TestWatchUpdate {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.update
}

// Drain removes and returns queued completions in run order. If the queue
// filled, only the newest completions are returned; the first marks any loss.
func (w *TestWatch) Drain() []TestWatchCompletion {
	w.mu.Lock()
	defer w.mu.Unlock()
	batch := w.completions
	if len(batch) > 0 {
		batch[0].Omitted = w.omitted
		w.completions = nil
		w.omitted = 0
	}
	return batch
}

// Close stops polling, terminates the active child, and waits for it to be reaped.
func (w *TestWatch) Close() {
	w.mu.Lock()
	w.closed = true
	started := w.started
	if started {
		w.cancel()
	}
	w.mu.Unlock()
	if started {
		<-w.done
	}
}

type testWatchResult struct {
	output string
	code   int
}

func (w *TestWatch) loop(ctx context.Context) {
	defer close(w.done)
	var result <-chan testWatchResult
	for {
		if ctx.Err() != nil {
			if result != nil {
				<-result
				w.mu.Lock()
				w.update.Running = false
				w.update.Revision++
				w.mu.Unlock()
			}
			return
		}
		if result == nil {
			w.mu.Lock()
			if w.pending && !w.closed {
				filter := w.update.Filter
				w.pending = false
				w.update.Running = true
				w.update.Revision++
				finished := make(chan testWatchResult, 1)
				result = finished
				go func() {
					output, code := w.run(ctx, filter)
					finished <- testWatchResult{output, code}
				}()
			}
			w.mu.Unlock()
		}
		select {
		case <-ctx.Done():
		case <-w.wake:
		case completed := <-result:
			w.mu.Lock()
			w.update.Running = false
			w.update.Revision++
			if !w.closed {
				w.update.Code = completed.code
				w.update.Completed++
				if len(w.completions) == testWatchCompletionLimit {
					copy(w.completions, w.completions[1:])
					w.completions = w.completions[:testWatchCompletionLimit-1]
					w.omitted++
				}
				w.completions = append(w.completions, TestWatchCompletion{
					Number: w.update.Completed,
					Output: completed.output,
					Code:   completed.code,
				})
			}
			w.mu.Unlock()
			result = nil
		}
	}
}

// Keep filesystem calls out of the scheduler: a blocked walk must not delay
// cancellation or reaping of the test process. Cancellation stops the walk
// as soon as the current filesystem call returns.
func (w *TestWatch) poll(ctx context.Context) {
	files := w.snapshot(ctx, w.root)
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	// Capture the baseline before starting the initial run so an edit
	// during that run cannot be swallowed by the baseline.
	w.requestRunLocked()
	w.mu.Unlock()
	ticker := time.NewTicker(testWatchInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			current := w.snapshot(ctx, w.root)
			if ctx.Err() != nil {
				return
			}
			if !maps.Equal(files, current) {
				files = current
				w.mu.Lock()
				if !w.closed {
					w.requestRunLocked()
				}
				w.mu.Unlock()
			}
		}
	}
}

// Don't parse the manifest here: a broken manifest should appear in the run's
// output without preventing the watcher from picking up a fix.
func testWatchRoot(input string) (string, error) {
	info, err := os.Stat(input)
	if err != nil {
		return "", fmt.Errorf("error reading path %s - %w", input, err)
	}
	if !info.IsDir() && (!info.Mode().IsRegular() || filepath.Ext(input) != ".ard") {
		return "", fmt.Errorf("expected an .ard file or directory: %s", input)
	}
	physical, err := filepath.EvalSymlinks(input)
	if err != nil {
		return "", err
	}
	start := physical
	if !info.IsDir() {
		start = filepath.Dir(physical)
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, "ard.toml")); err == nil {
			return dir, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if filepath.Dir(dir) == dir {
			return start, nil
		}
	}
}

type testWatchStamp struct {
	modTime time.Time
	size    int64
	mode    fs.FileMode
}

func testWatchSnapshot(ctx context.Context, root string) map[string]testWatchStamp {
	files := make(map[string]testWatchStamp)
	if ctx.Err() != nil {
		return nil
	}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root {
				if strings.HasPrefix(name, ".") || name == "ard-out" {
					return filepath.SkipDir
				}
				if _, err := os.Lstat(filepath.Join(path, "ard.toml")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		switch name {
		case "ard.toml", "ard.lock", "go.mod", "go.sum":
		default:
			if ext := filepath.Ext(name); ext != ".ard" && ext != ".go" {
				return nil
			}
		}
		if info, err := entry.Info(); err == nil {
			files[path] = testWatchStamp{info.ModTime(), info.Size(), info.Mode()}
		}
		return nil
	})
	return files
}

func testWatchChildArgs(args testArgs, filter string) []string {
	argv := []string{"test", args.Input}
	if args.FailFast {
		argv = append(argv, "--fail-fast")
	}
	if args.Race {
		argv = append(argv, "--race")
	}
	if args.NoSourceMap {
		argv = append(argv, "--no-source-map")
	}
	if args.CC != "" {
		argv = append(argv, "--cc", args.CC)
	}
	if args.CXX != "" {
		argv = append(argv, "--cxx", args.CXX)
	}
	if filter != "" {
		argv = append(argv, "--filter", filter)
	}
	return argv
}

func (w *TestWatch) runChild(ctx context.Context, filter string) (string, int) {
	cmd := exec.Command(w.executable, testWatchChildArgs(w.args, filter)...)
	cmd.Dir = w.cwd
	cmd.Env = append(cmd.Environ(), "CI=1", "NO_COLOR=1", "ARD_CPU_PROFILE=", testWatchSummaryEnv+"=1")
	cmd.WaitDelay = 500 * time.Millisecond
	var output testWatchOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := runTestWatchChild(ctx, cmd)
	if err == nil {
		return output.String(), 0
	}
	if cmd.ProcessState != nil {
		if code := cmd.ProcessState.ExitCode(); code > 0 {
			return output.String(), code
		}
	}
	if ctx.Err() == nil {
		_, _ = fmt.Fprintf(&output, "\nerror: %v\n", err)
	}
	return output.String(), 1
}

// Keep the cancellation select active until both the child and its output
// pipes are done. In particular, the child may exit before its descendants.
func runTestWatchChild(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	configureTestWatchChild(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	result := make(chan error, 1)
	go func() { result <- cmd.Wait() }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		killTestWatchChild(cmd.Process)
		<-result
		return ctx.Err()
	}
}

// testWatchOutput keeps the tail, including the test summary, even when test
// output is large. os/exec serializes writes when stdout and stderr share it.
type testWatchOutput struct {
	tail    []byte
	omitted bool
}

func (o *testWatchOutput) Write(p []byte) (int, error) {
	n := len(p)
	if n >= testWatchOutputLimit {
		o.omitted = o.omitted || n > testWatchOutputLimit || len(o.tail) > 0
		o.tail = append(o.tail[:0], p[n-testWatchOutputLimit:]...)
		return n, nil
	}
	if excess := len(o.tail) + n - testWatchOutputLimit; excess > 0 {
		o.omitted = true
		copy(o.tail, o.tail[excess:])
		o.tail = o.tail[:len(o.tail)-excess]
	}
	o.tail = append(o.tail, p...)
	return n, nil
}

func (o *testWatchOutput) String() string {
	var safe strings.Builder
	if o.omitted {
		safe.WriteString("[earlier output omitted]\n")
	}
	for _, r := range strings.ReplaceAll(string(o.tail), "\r\n", "\n") {
		switch {
		case r == '\n':
			safe.WriteByte('\n')
		case r == '\t':
			safe.WriteString("    ")
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			quoted := strconv.QuoteRuneToASCII(r)
			escape := quoted[1 : len(quoted)-1]
			if len(escape) == 2 {
				fmt.Fprintf(&safe, "\\x%02x", r)
			} else {
				safe.WriteString(escape)
			}
		default:
			safe.WriteRune(r)
		}
	}
	return safe.String()
}
