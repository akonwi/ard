#!/usr/bin/env python3
"""Exercise a built Ard release CLI against a small Unix PTY terminal stub."""

import fcntl
import os
from pathlib import Path
import pty
import re
import select
import struct
import subprocess
import sys
import tempfile
import termios
import time


QUERY = re.compile(rb"\x1b\[(?:c|6n)|\x1b\](10|11|4;\d+);\?(?:\x07|\x1b\\)")
CSI = re.compile(rb"\x1b\[[0-?]*[ -/]*[@-~]")
FOOTER = (b"Running tests", b"Filter", b"All tests", b"Enter rerun")
FOOTER_SGR = re.compile(rb"\x1b\[([0-9:;]*)m|" + b"|".join(FOOTER))
WATCH_ERROR = b"ard test --watch requires an interactive terminal with styling enabled"


def footer_styles(output):
    foreground, dim = None, False
    styles = {label: [] for label in FOOTER}
    for match in FOOTER_SGR.finditer(output):
        if match[1] is None:
            styles[match[0]].append((foreground, dim))
        elif match[1].startswith((b"38:2:", b"38;2;")):
            foreground = tuple(map(int, re.split(rb"[:;]", match[1])[-3:]))
        elif (match[1].startswith((b"38:5:", b"38;5;"))
              or re.fullmatch(rb"(?:3[0-7]|9[0-7])", match[1])):
            foreground = match[1]
        elif match[1] in (b"", b"0", b"39"):
            foreground = None
            if match[1] != b"39":
                dim = False
        elif match[1] in (b"2", b"22"):
            dim = match[1] == b"2"
    return styles


def contrast(fg, bg):
    def luminance(rgb):
        srgb = [value / 255 for value in rgb]
        linear = [value / 12.92 if value <= 0.04045 else ((value + 0.055) / 1.055) ** 2.4
                  for value in srgb]
        return sum(value * weight for value, weight in zip(linear, (0.2126, 0.7152, 0.0722)))

    low, high = sorted((luminance(fg), luminance(bg)))
    return (high + 0.05) / (low + 0.05)


def terminal_run(argv, cwd, env, theme=None, quit_after=None, key=b"\x1b", lose_theme=False):
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 80, 0, 0))
    original = termios.tcgetattr(slave)

    def attach():
        os.setsid()
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)

    output = b""
    counts = {}
    scan = 0
    sent_key = False
    focus_sent = False
    try:
        with subprocess.Popen(argv, cwd=cwd, env=env, stdin=slave, stdout=slave,
                              stderr=slave, preexec_fn=attach) as proc:
            try:
                deadline = time.monotonic() + 20
                while time.monotonic() < deadline:
                    readable, _, _ = select.select([master], [], [], 0.05)
                    if not readable:
                        if proc.poll() is not None:
                            break
                        # Avoid mixing input keys with CPR replies.
                        if lose_theme:
                            titles = footer_styles(output)[b"Filter"]
                            if not focus_sent and titles:
                                focus_sent = True
                                theme = "partial"
                                os.write(master, b"\x1b[I")
                            if not (focus_sent and titles and titles[-1] == (None, False)):
                                continue
                        if quit_after and not sent_key and quit_after in CSI.sub(b"", output):
                            os.write(master, key)
                            sent_key = True
                        continue
                    output += os.read(master, 65536)
                    for query in QUERY.finditer(output, scan):
                        scan = query.end()
                        seq, role = query[0], query[1]
                        if seq == b"\x1b[c":
                            os.write(master, b"\x1b[?62;22c")
                        elif seq == b"\x1b[6n":
                            os.write(master, b"\x1b[2;1R")
                        else:
                            counts[role] = counts.get(role, 0) + 1
                            if theme is not None and (theme != "partial" or role != b"11" or counts[role] == 1):
                                fg, bg = (b"ea", b"16") if theme == "dark" else (b"16", b"ea")
                                value = {b"10": (fg,) * 3, b"11": (bg,) * 3}.get(role, (b"39", b"6c", b"b8"))
                                os.write(master, b"\x1b]" + role + b";rgb:" + b"/".join(value) + b"\x1b\\")
                assert proc.poll() is not None, (argv, theme, output)
                assert not quit_after or sent_key, output
                assert termios.tcgetattr(slave) == original, "PTY state not restored"
                return proc.returncode, output, counts
            finally:
                if proc.poll() is None:
                    proc.kill()
    finally:
        os.close(master)
        os.close(slave)


def main(binary):
    env = dict(os.environ, TERM="xterm-256color", COLORTERM="truecolor", GOWORK="off")
    for name in ("NO_COLOR", "CI", "ARD_INTERNAL_BOXED_TEST_SUMMARY", "ARD_CPU_PROFILE"):
        env.pop(name, None)
    with tempfile.TemporaryDirectory() as cwd:
        source = Path(cwd, "palette_test.ard")
        source.write_text('test fn test_palette() Void!Str { Result::ok(()) }\n')
        (Path(cwd) / "ard.toml").write_text('name = "palette_test"\nard = ">= 0.50.0"\n')
        watch = [binary, "test", "--watch", source.name]
        ordinary = [binary, "test", source.name]

        paletted = {}
        for theme in ("dark", "light", "partial", None):
            code, out, counts = terminal_run(watch, cwd, env, theme, b"1 passed")
            assert code == 0, (theme, code, out)
            styles = footer_styles(out)
            assert all(styles.values()), (theme, styles)
            if theme in ("dark", "light"):
                assert counts.get(b"10", 0) >= 2 and counts.get(b"11", 0) >= 2, counts
                bg = ((0x16 if theme == "dark" else 0xea),) * 3
                for observations in styles.values():
                    for foreground, dim in observations:
                        assert not dim and (foreground is None or contrast(foreground, bg) >= 4.5), styles
                paletted[theme] = styles[b"Filter"][0][0]
                assert paletted[theme] is not None, styles
            else:
                assert all(style == (None, False) for values in styles.values() for style in values), styles
        assert paletted["light"] != paletted["dark"], paletted

        code, out, counts = terminal_run(watch, cwd, env, "dark", b"1 passed", lose_theme=True)
        titles = footer_styles(out)[b"Filter"]
        assert code == 0 and counts[b"11"] >= 3 and titles[0][0] is not None, (counts, titles)
        assert titles[-1] == (None, False), titles

        code, out, _ = terminal_run(watch, cwd, env | {"COLORTERM": ""}, "light", b"1 passed")
        styles = footer_styles(out)
        assert code == 0 and all(styles.values()), styles
        assert all(style == (None, False) for values in styles.values() for style in values), styles

        for should_pass in (True, False):
            result = 'Result::ok(())' if should_pass else r'Result::err("fixture \x1b[38:5:196mfailed")'
            source.write_text(f'test fn test_palette() Void!Str {{ {result} }}\n')
            label, slot = (b"PASS", b"2") if should_pass else (b"FAIL", b"1")
            summary = b"1 passed" if should_pass else b"1 failed"
            code, out, _ = terminal_run(watch, cwd, env, quit_after=summary)
            assert code == (0 if should_pass else 1), out
            assert re.search(rb"Test run 1: \x1b\[(?:3|38[:;]5[:;])" + slot + rb"m" + label +
                             rb"\x1b\[(?:39|0)?m", out), out
            assert summary in out, out
            if not should_pass:
                assert b"\x1b[38:5:196m" not in out and rb"fixture \x1b[38:5:196mfailed" in out, out
        code, out, _ = terminal_run(watch, cwd, env, quit_after=b"1 failed", key=b"\x03")
        assert code == 130, out
        source.write_text('test fn test_palette() Void!Str { Result::ok(()) }\n')

        for override in ({"NO_COLOR": ""}, {"CI": "1"}, {"TERM": "dumb"}):
            code, out, queries = terminal_run(watch, cwd, env | override)
            assert code == 1 and WATCH_ERROR in out and b"\x1b" not in out and not queries, out
        rejected = subprocess.run(watch, cwd=cwd, env=env, capture_output=True, timeout=20)
        assert rejected.returncode == 1 and rejected.stdout == b"", rejected
        assert WATCH_ERROR in rejected.stderr and b"\x1b" not in rejected.stderr, rejected

        for override in ({}, {"NO_COLOR": ""}, {"CI": "1"}, {"TERM": "dumb"}):
            code, out, queries = terminal_run([binary, "help"], cwd, env | override)
            assert code == 0 and not queries and b"Usage:" in CSI.sub(b"", out), out
            assert (b"\x1b[" in out) == (not override), out
        plain = subprocess.run(ordinary, cwd=cwd, env=env, capture_output=True, timeout=20)
        assert plain.returncode == 0 and not plain.stderr, plain
        assert b"1 passed; 0 failed; 0 panicked" in plain.stdout and b"\x1b" not in plain.stdout, plain
    print("watch PTY palette and plain-output checks passed")


if __name__ == "__main__":
    main(str(Path(sys.argv[1]).resolve()))
