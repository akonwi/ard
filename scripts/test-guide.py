#!/usr/bin/env python3
"""Check a standalone Ard release binary: python3 scripts/test-guide.py /path/to/ard."""

import argparse
import codecs
from contextlib import suppress
import errno
import fcntl
import json
import os
from pathlib import Path
import pty
import re
import select
import shutil
import signal
import struct
import subprocess
import sys
import tempfile
import termios
import time
import unicodedata


TIMEOUT = 10
TUPLES_REF = "/guide/types/#tuples"
TUPLES_TEXT = "A tuple groups two or more values"
ENTER, ESC = b"\r", b"\x1b"
UP, DOWN = b"\x1b[A", b"\x1b[B"
CONTROL = re.compile(r"[\x00-\x08\x0b-\x1f\x7f-\x9f]")
# Recognize the CSI and string controls used by full-screen terminal renderers.
ESCAPE = re.compile(r"\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)"
                    r"|[P_X^][^\x1b]*\x1b\\|[^\[\]P_X^])")


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def plain_checks(binary, cwd, env):
    def run(*args):
        result = subprocess.run([binary, "guide", *args], cwd=cwd, env=env,
                                stdin=subprocess.DEVNULL, capture_output=True, timeout=TIMEOUT)
        label = f"ard guide {' '.join(args)}"
        require(result.returncode == 0 and not result.stderr,
                f"{label}: exit {result.returncode}, stderr={result.stderr!r}, stdout={result.stdout[:800]!r}")
        text = result.stdout.decode("utf-8")
        require(text.strip() and not CONTROL.search(text), f"{label}: expected nonempty plain stdout")
        return text

    index = run()
    for ref in ("/guide/overview/", "/guide/types/", "/getting-started/installation/"):
        require(ref in index, f"guide index: missing {ref}")

    hits = run("tuples")
    require(hits == run("tuples"), "guide search output changed between identical runs")
    require(TUPLES_REF in hits, f"guide search: missing the tuples reference\n{hits[:1200]}")
    phrase_hits = run('"tuple groups"')
    require(TUPLES_REF in phrase_hits and TUPLES_TEXT.lower() in phrase_hits.lower(),
            f"guide phrase search: missing the tuples reference or snippet\n{phrase_hits[:1200]}")

    structured = run("--json", "--limit", "1", '"tuple groups"')
    require(structured == run("--json", "--limit", "1", '"tuple groups"'),
            "guide JSON search changed between identical runs")
    parsed = json.loads(structured)
    require(len(parsed) == 1 and set(parsed[0]) == {"ref", "page", "section", "snippet"}
            and parsed[0]["ref"] == TUPLES_REF and parsed[0]["section"] == "Tuples",
            f"guide JSON search: unexpected results {parsed!r}")
    require(json.loads(run("--json", "zzzzguide-no-match-zzzz")) == [],
            "guide JSON search: expected an empty array")

    section = run("--open", TUPLES_REF)
    require(TUPLES_TEXT in section and "fn min_max" in section,
            f"guide --open: missing tuples prose or example\n{section[:1200]}")
    require("What Ard makes explicit" in run("--open", "/#principles-title"),
            "guide --open: missing the embedded MDX section")
    require("No matching sections" in run("zzzzguide-no-match-zzzz"), "missing no-match output")
    help_text = run("--help")
    require(all(flag in help_text for flag in ("guide", "--open", "--json")), "guide --help: missing guide usage")


class Screen:
    """Small terminal stub for visible text and emitted style attributes."""

    def __init__(self, rows, cols):
        self.cells = []
        self.row = self.col = 0
        self.alternate = False
        self.cursor_hidden = False
        self.styles = []
        self.decoder = codecs.getincrementaldecoder("utf-8")("replace")
        self.pending = ""
        self.resize(rows, cols)

    def resize(self, rows, cols):
        self.cells = [(line + [" "] * cols)[:cols] for line in self.cells[:rows]]
        self.cells.extend([[" "] * cols for _ in range(rows - len(self.cells))])
        self.rows, self.cols = rows, cols
        self.move(self.row, self.col)

    def move(self, row, col):
        self.row = min(self.rows - 1, max(0, row))
        self.col = min(self.cols - 1, max(0, col))

    def text(self):
        return "\n".join("".join(line).rstrip() for line in self.cells)

    def escape(self, seq):
        if seq in ("\x1b[c", "\x1b[0c"):
            return b"\x1b[?62;22c"
        if seq == "\x1b[6n":
            return f"\x1b[{self.row + 1};{min(self.col + 1, self.cols)}R".encode()
        color = re.fullmatch(r"\x1b\](10|11|4;\d+);\?(?:\x07|\x1b\\)", seq)
        if color:
            rgb = {"10": "ea/ea/ea", "11": "16/16/16"}.get(color[1], "91/b5/ff")
            return f"\x1b]{color[1]};rgb:{rgb}\x1b\\".encode()
        if not seq.startswith("\x1b["):
            return b""
        params, op = seq[2:-1], seq[-1]
        if op == "m":
            self.styles.append(params)
        elif op in "hl" and params.startswith("?"):
            modes = params[1:].split(";")
            if any(mode in modes for mode in ("47", "1047", "1049")):
                self.alternate = op == "h"
                self.cells = [[" "] * self.cols for _ in range(self.rows)]
                self.move(0, 0)
            if "25" in modes:
                self.cursor_hidden = op == "l"
        elif re.fullmatch(r"[0-9;]*", params):
            numbers = [int(n or 0) for n in params.split(";")]
            first = numbers[0]
            if op in "Hf":
                self.move((first or 1) - 1, ((numbers + [1])[1] or 1) - 1)
            elif op in "ABCD":
                dr, dc = {"A": (-1, 0), "B": (1, 0), "C": (0, 1), "D": (0, -1)}[op]
                self.move(self.row + dr * (first or 1), self.col + dc * (first or 1))
            elif op == "G":
                self.move(self.row, (first or 1) - 1)
            elif op == "J" and first in (0, 2):
                for row in range(0 if first == 2 else self.row, self.rows):
                    start = self.col if first == 0 and row == self.row else 0
                    self.cells[row][start:] = [" "] * (self.cols - start)
            elif op in "KX":
                start = 0 if op == "K" and first in (1, 2) else self.col
                end = (min(self.cols, self.col + (first or 1)) if op == "X"
                       else self.col + 1 if first == 1 else self.cols)
                self.cells[self.row][start:end] = [" "] * (end - start)
        return b""

    def feed(self, data):
        self.pending += self.decoder.decode(data)
        replies = []
        i = 0
        while i < len(self.pending):
            char = self.pending[i]
            if char == "\x1b":
                match = ESCAPE.match(self.pending, i)
                if not match:  # An escape sequence can straddle reads.
                    break
                replies.append(self.escape(match[0]))
                i = match.end()
                continue
            if char == "\r":
                self.col = 0
            elif char == "\n":
                self.move(self.row + 1, self.col)
            elif char == "\b":
                self.move(self.row, self.col - 1)
            elif char >= " " and not unicodedata.combining(char):
                width = 2 if unicodedata.east_asian_width(char) in ("W", "F") else 1
                if self.col + width <= self.cols:
                    self.cells[self.row][self.col:self.col + width] = [char] + [""] * (width - 1)
                    self.col += width
            i += 1
        self.pending = self.pending[i:]
        return b"".join(replies)


class Terminal:
    def __init__(self, argv, cwd, env):
        self.argv, self.cwd, self.env = argv, cwd, env
        self.screen = Screen(28, 96)
        self.tail = b""

    def __enter__(self):
        self.master, self.slave = pty.openpty()
        self.original = termios.tcgetattr(self.slave)

        def attach():
            os.setsid()
            fcntl.ioctl(0, termios.TIOCSCTTY, 0)

        try:
            self.resize(self.screen.rows, self.screen.cols)
            self.proc = subprocess.Popen(self.argv, cwd=self.cwd, env=self.env,
                                         stdin=self.slave, stdout=self.slave, stderr=self.slave,
                                         preexec_fn=attach)
        except BaseException:
            os.close(self.master)
            os.close(self.slave)
            raise
        return self

    def __exit__(self, *_):
        try:
            if self.proc.poll() is None:
                with suppress(ProcessLookupError):
                    os.killpg(self.proc.pid, signal.SIGKILL)
            self.proc.wait(timeout=TIMEOUT)
        finally:
            os.close(self.master)
            os.close(self.slave)

    def resize(self, rows, cols):
        self.screen.resize(rows, cols)
        # TIOCSWINSZ also delivers SIGWINCH to the terminal's foreground group.
        fcntl.ioctl(self.slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))

    def read(self, timeout):
        if not select.select([self.master], [], [], timeout)[0]:
            return False
        try:
            data = os.read(self.master, 65536)
        except OSError as exc:
            if exc.errno == errno.EIO:
                return False
            raise
        if not data:
            return False
        self.tail = (self.tail + data)[-1200:]
        reply = self.screen.feed(data)
        if reply and self.proc.poll() is None:
            self.send(reply)
        return True

    def send(self, keys):
        os.write(self.master, keys)

    def diagnostics(self):
        return f"exit={self.proc.poll()}, screen:\n{self.screen.text()}\nPTY tail: {self.tail!r}"

    def wait(self, label, predicate):
        deadline = time.monotonic() + TIMEOUT
        while time.monotonic() < deadline:
            # Drain available output before checking a screen so that a partial
            # paint cannot look like a successful navigation transition.
            if self.read(0.03):
                continue
            if self.proc.poll() is not None:
                break
            if predicate():
                return
        raise AssertionError(f"PTY: waiting for {label}; {self.diagnostics()}")

    def see(self, label, header, *words, selected=None):
        # Check the top row separately: the footer also names other modes.
        def matches():
            lines = self.screen.text().split("\n")
            text = " ".join(" ".join(lines).lower().split())
            return (self.screen.alternate and header.lower() in " ".join(lines[0].lower().split())
                    and all(word.lower() in text for word in words)
                    and (selected is None or any(line.startswith("> ") and selected in line
                                                  for line in lines[1:])))

        self.wait(label, matches)

    def finish(self, keys, expected):
        self.send(keys)
        deadline = time.monotonic() + TIMEOUT
        while time.monotonic() < deadline:
            if not self.read(0.03) and self.proc.poll() is not None:
                break
        require(self.proc.poll() == expected, f"PTY: expected exit {expected}; {self.diagnostics()}")
        require(not self.screen.alternate and not self.screen.cursor_hidden,
                f"PTY: alternate screen or cursor not restored; {self.diagnostics()}")
        require(termios.tcgetattr(self.slave) == self.original, "PTY: terminal attributes not restored")


def has_foreground_style(styles):
    return any(re.search(r"(?:^|;)(?:38[;:]|(?:3[0-7]|9[0-7])(?:;|$))", style)
               for style in styles)


def interactive_checks(binary, cwd, env):
    argv = [binary, "guide"]
    with Terminal(argv, cwd, env) as tty:
        tty.see("overview landing", "/guide/overview/", "Documentation")
        tty.send(b"b")
        tty.see("browse index", "Ard Guide / Browse", "Overview", "Types")
        tty.send(b"g")
        tty.see("first page selected", "Ard Guide / Browse", selected=" ·  /")
        # Derive the first two references from the list, not corpus ordering.
        refs = re.findall(r"^>? +[^\n]+ · +(\S+)$", tty.screen.text(), re.MULTILINE)
        require(len(refs) >= 2, f"PTY: expected at least two index entries; {tty.diagnostics()}")
        first, second = refs[:2]
        for key, ref in ((DOWN, second), (UP, first), (b"j", second), (b"k", first), (DOWN, second)):
            tty.send(key)
            tty.see(f"selection after {key!r}", "Ard Guide / Browse", selected=" ·  " + ref)
        tty.send(ENTER)
        tty.see("opened selected index entry", second)
        tty.send(ESC)
        tty.see("Esc back to browse", "Ard Guide / Browse", selected=" ·  " + second)

        tty.send(b"/")
        tty.see("search prompt", "Ard Guide / Search")
        tty.send(b'"tuple groups"')
        tty.see("typed query", "Ard Guide / Search", '> "tuple groups"')
        tty.resize(2, 40)
        tty.see("query remains visible at two rows", "Ard Guide / Search", '> "tuple groups"')
        tty.resize(28, 96)
        tty.send(ENTER)
        tty.see("tuples search results", "Ard Guide / Results", "Tuples", TUPLES_REF)
        tty.send(b"/")
        tty.see("edit results query", "Ard Guide / Search", '> "tuple groups"')
        tty.send(b"\x7f")
        tty.see("query edited", "Ard Guide / Search", '> "tuple groups')
        tty.send(ESC)
        tty.see("edit cancelled", "Ard Guide / Results", 'Query: "tuple groups"', TUPLES_REF)
        tty.screen.styles.clear()
        tty.send(ENTER)
        tty.see("opened matching section", TUPLES_REF, TUPLES_TEXT, "│ fn min_max")
        require(has_foreground_style(tty.screen.styles), "PTY: expected styled foreground in reader")
        require(any(re.search(r"(?:^|;)48[;:]", style) for style in tty.screen.styles),
                "PTY: expected a code card background")
        tty.resize(30, 132)
        tty.see("three-pane reader", TUPLES_REF, "Documentation", "On this page", "╭─ Ard", "╰─")
        tty.send(b"\t")
        tty.see("sidebar focus", TUPLES_REF, selected="Types")
        tty.send(DOWN)
        tty.see("sidebar selection", TUPLES_REF, selected="Variables")
        tty.send(ENTER)
        tty.see("open sidebar page", "/guide/variables/")
        tty.send(ESC)
        tty.see("back from sidebar", TUPLES_REF)
        # Return to the article before cycling backwards to the outline.
        tty.send(b"\x1b[Z")
        tty.send(b"\x1b[Z")
        tty.send(UP)
        tty.send(ENTER)
        tty.see("open outline heading", "/guide/types/#collections")
        tty.send(ESC)
        tty.see("back from outline rail", TUPLES_REF)
        tty.resize(6, 132)
        tty.wait("short terminal hides rails without losing section", lambda:
                 TUPLES_REF in tty.screen.text() and "Tuples" in tty.screen.text()
                 and "Documentation" not in tty.screen.text() and "On this page" not in tty.screen.text())
        tty.resize(28, 96)
        tty.see("sidebar restored", TUPLES_REF, "Documentation", TUPLES_TEXT)

        tty.send(b"l")
        tty.see("links picker", "Ard Guide / Links", selected="Matching on Tuples")
        tty.send(ENTER)
        tty.see("followed section link", "/guide/pattern-matching/#matching-on-tuples",
                "A tuple can be matched with tuple patterns")
        tty.send(ESC)
        tty.see("back to links", "Ard Guide / Links")
        tty.send(ESC)
        tty.see("back from links", TUPLES_REF, TUPLES_TEXT)

        tty.send(b"o")
        tty.see("outline picker", "Ard Guide / Outline", "Built-in Types", "Tuples")
        tty.send(DOWN)
        tty.see("outline heading selected", "Ard Guide / Outline", selected="Built-in Types")
        tty.send(ENTER)
        tty.see("opened outline heading", "/guide/types/#built-in-types", "These types map directly onto Go")
        tty.send(ESC)
        tty.see("back to outline", "Ard Guide / Outline")
        tty.send(ESC)
        tty.see("back from outline", TUPLES_REF, TUPLES_TEXT)

        tty.send(b"?")
        tty.see("keyboard help", "Ard Guide / Help", "Open selected page", "Esc / Backspace")
        tty.send(ESC)
        tty.see("closed help", TUPLES_REF, TUPLES_TEXT)

        for rows, cols in ((16, 68), (28, 96)):
            tty.resize(rows, cols)
            tty.wait(f"footer moved after resize to {cols}x{rows}",
                     lambda: tty.screen.alternate and "Esc Back" in tty.screen.text().split("\n")[-1])
            tty.see("section still visible after resize", TUPLES_REF, TUPLES_TEXT)
        tty.send(b"G")
        tty.see("jump to document end", "/guide/types/", "Generic Syntax", "See Generics for more.")
        tty.send(ESC)
        tty.see("back to the same search after reading", "Ard Guide / Results", TUPLES_REF)
        tty.finish(b"q", 0)

    with Terminal(argv, cwd, {**env, "NO_COLOR": "1"}) as tty:
        tty.see("monochrome overview", "/guide/overview/")
        tty.send(b"b")
        tty.see("monochrome browse", "Ard Guide / Browse")
        tty.send(b'/"tuple groups"')
        tty.send(ENTER)
        tty.see("monochrome search results", "Ard Guide / Results", TUPLES_REF)
        tty.send(ENTER)
        tty.see("monochrome reader", TUPLES_REF, "│ fn min_max")
        require(not has_foreground_style(tty.screen.styles), "PTY: NO_COLOR emitted a custom foreground")
        require(not any(re.search(r"(?:^|;)48[;:]", style) for style in tty.screen.styles),
                "PTY: NO_COLOR emitted a custom background")
        require(any("7" in style.split(";") for style in tty.screen.styles),
                "PTY: NO_COLOR lost the reverse-video selection")
        tty.finish(b"\x03", 130)


def mouse_checks(binary, cwd, env):
    with Terminal([binary, "guide"], cwd, env) as tty:
        tty.resize(44, 132)
        tty.see("mouse-ready reader", "/guide/overview/", "Documentation", "On this page")

        def mouse(x, y, button=0):
            tty.send(f"\x1b[<{button};{x + 1};{y + 1}M".encode())
            if button == 0:
                tty.send(f"\x1b[<0;{x + 1};{y + 1}m".encode())

        def click(label, start=0, end=None):
            for y, line in enumerate(tty.screen.text().splitlines()):
                x = line.find(label, start, end)
                if x >= 0:
                    mouse(x, y)
                    return
            raise AssertionError(f"mouse: missing {label!r}; {tty.diagnostics()}")

        click("Types", end=19)
        tty.see("clicked sidebar page", "/guide/types/", "On this page", "Tuples")
        click("Tuples", start=112)
        tty.see("clicked outline heading", TUPLES_REF, "A tuple groups")
        mouse(50, 8, 65)
        tty.wait("wheel down moves article", lambda: "A tuple groups" not in tty.screen.text())
        mouse(50, 8, 64)
        tty.see("wheel up returns to heading", TUPLES_REF, "A tuple groups")
        click("Matching on Tuples", start=20, end=110)
        tty.see("clicked inline docs link", "/guide/pattern-matching/#matching-on-tuples")
        click("/ Search")
        tty.see("clicked Search shortcut", "Ard Guide / Search")
        tty.send(b'"tuple groups"')
        tty.send(ENTER)
        tty.see("search result ready for click", "Ard Guide / Results", "Tuples")
        click("> Types")
        tty.see("clicked search result", TUPLES_REF, "A tuple groups")
        tty.resize(30, 68)
        tty.see("narrow reader ready", TUPLES_REF, "b Browse")
        click("b Browse")
        tty.see("clicked Browse in narrow reader", "Ard Guide / Browse", "Overview")
        click("Overview")
        tty.see("clicked page in narrow index", "/guide/overview/")
        tty.finish(b"q", 0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("artifact", type=Path, help="path to the built Ard release executable")
    args = parser.parse_args()
    artifact = args.artifact.resolve()
    if not artifact.is_file() or not os.access(artifact, os.X_OK):
        parser.error(f"not an executable file: {artifact}")

    with tempfile.TemporaryDirectory(prefix="ard-guide-") as temp:
        root = Path(temp)
        for name in ("bin", "cwd", "home", "path"):
            (root / name).mkdir()
        binary = shutil.copy2(artifact, root / "bin" / "ard")
        # No checkout, adjacent files, installed tools, or user config. A dead
        # loopback proxy catches accidental standard HTTP(S) fetches; this is
        # not an OS-level network sandbox.
        proxy = "http://127.0.0.1:1"
        env = {"HOME": str(root / "home"), "PATH": str(root / "path"), "LC_ALL": "C",
               "TERM": "xterm-256color", "COLORTERM": "truecolor", "GOWORK": "off",
               "HTTP_PROXY": proxy, "HTTPS_PROXY": proxy, "ALL_PROXY": proxy,
               "http_proxy": proxy, "https_proxy": proxy, "all_proxy": proxy}
        plain_checks(binary, root / "cwd", env)
        interactive_checks(binary, root / "cwd", env)
        mouse_checks(binary, root / "cwd", env)
    print("Guide standalone and Unix PTY checks passed")


if __name__ == "__main__":
    try:
        main()
    except (AssertionError, OSError, subprocess.SubprocessError, UnicodeError) as exc:
        sys.exit(f"Guide check failed: {exc}")
