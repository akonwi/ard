package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func TestWatchTerminalRestoresPTY(t *testing.T) {
	const helperEnv = "ARD_TEST_WATCH_TERMINAL_HELPER"
	if mode := os.Getenv(helperEnv); mode != "" {
		// stdin is not a tty; the guard must snapshot the controlling PTY.
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer tty.Close()
		if mode != "timeout" {
			n, err := strconv.Atoi(mode)
			if err != nil {
				t.Fatal(err)
			}
			code := RunTestWatchUI(func(guard *TestWatchTerminal) int {
				if _, err := term.MakeRaw(int(tty.Fd())); err != nil {
					panic(err)
				}
				guard.Ready()
				if err := syscall.Kill(os.Getpid(), syscall.Signal(n)); err != nil {
					panic(err)
				}
				select {} // Simulate a blocked terminal parser after the signal.
			})
			os.Exit(code)
		}
		enteredRaw := make(chan error, 1)
		unblock := make(chan struct{})
		defer close(unblock)
		code, err := runTerminalTestWatchUI(func(guard *TestWatchTerminal) int {
			_, err := term.MakeRaw(int(tty.Fd()))
			enteredRaw <- err
			guard.Ready()
			guard.Stop()
			<-unblock // Simulate a terminal parser that never wakes to shut down.
			return 0
		})
		if code != 1 || err == nil || !strings.Contains(err.Error(), "shutdown timed out") {
			t.Fatalf("got (%d, %v), want shutdown timeout", code, err)
		}
		if err := <-enteredRaw; err != nil {
			t.Fatal(err)
		}
		return
	}

	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open PTY: %v", err)
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	original, err := term.GetState(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		mode string
		code int
	}{
		{"ordinary timeout", "timeout", 0},
		{"SIGINT", strconv.Itoa(int(syscall.SIGINT)), 130},
		{"SIGTERM", strconv.Itoa(int(syscall.SIGTERM)), 143},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWatchTerminalRestoresPTY$")
			cmd.Env = append(os.Environ(), helperEnv+"="+tt.mode)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
			cmd.Stdout = slave
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tt.code || tt.code == 0 && err != nil {
				t.Fatalf("PTY helper: want exit %d, got %v\n%s", tt.code, err, stderr.String())
			}
			if tt.code != 0 && !strings.Contains(stderr.String(), "shutdown timed out") {
				t.Fatalf("missing timeout error: %s", stderr.String())
			}
			current, err := term.GetState(int(slave.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(current, original) {
				t.Fatal("terminal attributes were not restored after timeout")
			}
		})
	}
}
