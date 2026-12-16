package cli

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestWatchTerminalReadyDisarmsStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		code, err := runTestWatchUI(func(guard *TestWatchTerminal) int {
			guard.Ready()
			time.Sleep(2 * testWatchStartupTimeout)
			guard.Stop()
			return 130
		}, nil, func() error {
			t.Error("restored terminal on normal exit")
			return nil
		})
		if code != 130 || err != nil {
			t.Fatalf("got (%d, %v), want (130, nil)", code, err)
		}
	})
}

func TestWatchTerminalTimeouts(t *testing.T) {
	for _, tt := range []struct {
		name, phase string
		arm         func(*TestWatchTerminal, chan<- os.Signal)
		want        time.Duration
		code        int
	}{
		{"startup", "startup", func(*TestWatchTerminal, chan<- os.Signal) {}, testWatchStartupTimeout, 1},
		{"shutdown", "shutdown", func(guard *TestWatchTerminal, _ chan<- os.Signal) {
			guard.Ready()
			guard.Stop()
			time.Sleep(testWatchShutdownTimeout / 2)
			guard.Stop() // A second request must not extend shutdown.
		}, testWatchShutdownTimeout, 1},
		{"signal before ready", "shutdown", func(guard *TestWatchTerminal, signals chan<- os.Signal) {
			signals <- os.Interrupt
			guard.Ready()
		}, testWatchShutdownTimeout, 130},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				signals := make(chan os.Signal, 1)
				finish := make(chan struct{})
				defer close(finish)
				restoreErr := errors.New("terminal restore failed")
				restores := 0
				started := time.Now()
				code, err := runTestWatchUI(func(guard *TestWatchTerminal) int {
					tt.arm(guard, signals)
					<-finish
					return 0
				}, signals, func() error {
					restores++
					return restoreErr
				})
				if code != tt.code || !errors.Is(err, restoreErr) || !strings.Contains(err.Error(), tt.phase+" timed out") || restores != 1 {
					t.Fatalf("got (%d, %v), %d restores", code, err, restores)
				}
				if elapsed := time.Since(started); elapsed != tt.want {
					t.Fatalf("timed out after %s, want %s", elapsed, tt.want)
				}
			})
		})
	}
}

func TestWatchTerminalSignalOverridesUIStatus(t *testing.T) {
	for _, tc := range []struct {
		signal os.Signal
		code   int
	}{{os.Interrupt, 130}, {syscall.SIGTERM, 143}} {
		t.Run(tc.signal.String(), func(t *testing.T) {
			signals := make(chan os.Signal, 1)
			code, err := runTestWatchUI(func(guard *TestWatchTerminal) int {
				guard.Ready()
				signals <- tc.signal
				return 7
			}, signals, func() error {
				t.Error("restored terminal on normal exit")
				return nil
			})
			if code != tc.code || err != nil {
				t.Fatalf("got (%d, %v), want (%d, nil)", code, err, tc.code)
			}
		})
	}
}
