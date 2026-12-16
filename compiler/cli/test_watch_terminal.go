package cli

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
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

// RunTestWatchUI runs the UI with terminal recovery. Report recovery errors
// without losing an interrupt's exit status at the Ard Result boundary.
func RunTestWatchUI(run func(*TestWatchTerminal) int) int {
	code, err := runTerminalTestWatchUI(run)
	if err != nil {
		ReportError(os.Stderr, err)
	}
	return code
}

func runTestWatchUI(run func(*TestWatchTerminal) int, signals <-chan os.Signal, restore func() error) (int, error) {
	guard := &TestWatchTerminal{
		wake:     make(chan struct{}, 1),
		deadline: time.Now().Add(testWatchStartupTimeout),
	}
	result := make(chan int, 1)
	go func() { result <- run(guard) }()

	var signalCode int
	handleSignal := func(sig os.Signal, ok bool) {
		if !ok {
			signals = nil
			return
		}
		if signalCode == 0 {
			switch sig {
			case os.Interrupt:
				signalCode = 130
			case syscall.SIGTERM:
				signalCode = 143
			}
		}
		guard.Stop()
	}
	exitCode := func(code int) int {
		// Cooper can finish before the watchdog selects its notification.
		select {
		case sig, ok := <-signals:
			handleSignal(sig, ok)
		default:
		}
		if signalCode != 0 {
			return signalCode
		}
		return code
	}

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
				return exitCode(code), nil
			default:
			}
			err := fmt.Errorf("test watch terminal %s timed out", phase)
			if restoreErr := restore(); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore test watch terminal: %w", restoreErr))
			}
			return exitCode(1), err
		}

		select {
		case code := <-result:
			return exitCode(code), nil
		case <-guard.wake:
		case <-alarm:
		case sig, ok := <-signals:
			handleSignal(sig, ok)
		}
	}
}
