package diagnostics

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestColorModeOnTerminal(t *testing.T) {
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
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()

	for _, tt := range []struct {
		name, ci, term string
		noColor        bool
		wantAuto       bool
	}{
		{name: "interactive", term: "xterm", wantAuto: true},
		{name: "CI", ci: "true", term: "xterm"},
		{name: "NO_COLOR set but empty", term: "xterm", noColor: true},
		{name: "dumb terminal", term: "dumb"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CI", tt.ci)
			t.Setenv("TERM", tt.term)
			t.Setenv("NO_COLOR", "")
			if !tt.noColor {
				if err := os.Unsetenv("NO_COLOR"); err != nil {
					t.Fatal(err)
				}
			}
			if got := colorEnabled(tty, ColorAuto); got != tt.wantAuto {
				t.Fatalf("ColorAuto = %v, want %v", got, tt.wantAuto)
			}
			if !colorEnabled(tty, ColorAlways) || colorEnabled(tty, ColorNever) {
				t.Fatal("explicit color modes should override environment")
			}
		})
	}
}
