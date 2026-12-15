package cli

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

const (
	testWatchStartupTimeout  = 5 * time.Second
	testWatchShutdownTimeout = time.Second
)

// TestWatchTerminal bounds terminal startup and shutdown for test watch mode.
// Its methods may be called from different goroutines.
type TestWatchTerminal struct {
	mu       sync.Mutex
	wake     chan struct{}
	deadline time.Time
	stopping bool
}

// Ready disarms the startup timeout. Call it after the UI starts successfully.
func (t *TestWatchTerminal) Ready() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stopping {
		t.deadline = time.Time{}
		t.notify()
	}
}

// Stop arms the shutdown timeout. Call it before destroying the UI. Repeated
// calls do not extend the deadline.
func (t *TestWatchTerminal) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stopping {
		t.stopping = true
		t.deadline = time.Now().Add(testWatchShutdownTimeout)
		t.notify()
	}
}

func (t *TestWatchTerminal) notify() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *TestWatchTerminal) timeout() (time.Time, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopping {
		return t.deadline, "shutdown"
	}
	return t.deadline, "startup"
}

func runTestWatchUI(run func(*TestWatchTerminal) int, signals <-chan os.Signal, restore func() error) (int, error) {
	guard := &TestWatchTerminal{
		wake:     make(chan struct{}, 1),
		deadline: time.Now().Add(testWatchStartupTimeout),
	}
	result := make(chan int, 1)
	go func() { result <- run(guard) }()

	timer := time.NewTimer(testWatchStartupTimeout)
	defer timer.Stop()
	for {
		deadline, phase := guard.timeout()
		var alarm <-chan time.Time
		if deadline.IsZero() {
			timer.Stop()
		} else if remaining := time.Until(deadline); remaining > 0 {
			timer.Reset(remaining)
			alarm = timer.C
		} else {
			select {
			case code := <-result:
				return code, nil
			default:
			}
			err := fmt.Errorf("test watch terminal %s timed out", phase)
			if restoreErr := restore(); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore test watch terminal: %w", restoreErr))
			}
			return 1, err
		}

		select {
		case code := <-result:
			return code, nil
		case <-guard.wake:
		case <-alarm:
		case _, ok := <-signals:
			if ok {
				guard.Stop()
			} else {
				signals = nil
			}
		}
	}
}
