package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func TestWatchTerminalRestoresPTY(t *testing.T) {
	const helperEnv = "ARD_TEST_WATCH_TERMINAL_HELPER"
	if os.Getenv(helperEnv) == "1" {
		// stdin is not a tty; the guard must snapshot the controlling PTY.
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer tty.Close()
		enteredRaw := make(chan error, 1)
		unblock := make(chan struct{})
		defer close(unblock)
		code, err := RunTestWatchUI(func(guard *TestWatchTerminal) int {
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

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWatchTerminalRestoresPTY$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	cmd.Stdout = slave
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("PTY helper: %v\n%s", err, stderr.String())
	}
	current, err := term.GetState(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(current, original) {
		t.Fatal("terminal attributes were not restored after timeout")
	}
}
