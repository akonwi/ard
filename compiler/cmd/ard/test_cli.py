"""Linux pipe and PTY smoke tests; optional paired startup measurements."""

import argparse
import errno
import gzip
import os
from pathlib import Path
import pty
import re
import shutil
import statistics
import subprocess
import tempfile
import termios
import threading
import time


ROOT = Path(__file__).resolve().parents[3]
GOOD = "samples/fizzbuzz.ard"
BAD = "cmd/ard/fixtures/type-error.ard"
ANSI = re.compile(rb"\x1b\[[0-9;]*m")
ENV = {k: v for k, v in os.environ.items() if k not in {"CI", "NO_COLOR"}}
ENV["TERM"] = "xterm-256color"
ENV["GOWORK"] = "off"


def run(binary, args, tty=None, **env):
    if tty is None:
        result = subprocess.run(
            [binary, *args], cwd=ROOT / "compiler", env=ENV | env,
            stdin=subprocess.DEVNULL, capture_output=True, timeout=30,
        )
        return result.returncode, result.stdout, result.stderr

    master, slave = pty.openpty()
    chunks = []
    read_errors = []

    def drain():
        while True:
            try:
                block = os.read(master, 8192)
            except OSError as error:
                if error.errno != errno.EIO:  # Linux signals PTY EOF with EIO.
                    read_errors.append(error)
                break
            if not block:
                break
            chunks.append(block)

    reader = threading.Thread(target=drain, daemon=True)
    try:
        try:
            original = termios.tcgetattr(slave)
            reader.start()
            result = subprocess.run(
                [binary, *args], cwd=ROOT / "compiler", env=ENV | env,
                stdin=subprocess.DEVNULL, start_new_session=True, timeout=30,
                stdout=slave if tty == "stdout" else subprocess.PIPE,
                stderr=slave if tty == "stderr" else subprocess.PIPE,
            )
            assert termios.tcgetattr(slave) == original, args
        finally:
            os.close(slave)
        reader.join(timeout=5)
        if reader.is_alive():
            raise TimeoutError("PTY did not close")
        if read_errors:
            raise read_errors[0]
        data = b"".join(chunks).replace(b"\r\n", b"\n")
    finally:
        os.close(master)
    out = data if tty == "stdout" else result.stdout
    err = data if tty == "stderr" else result.stderr
    return result.returncode, out, err


def smoke(poc, installed):
    code, help_text, err = run(poc, ["help"])
    assert code == 0 and not err and b"\x1b" not in help_text
    for heading in (b"Usage:", b"Build and run", b"Dependencies", b"Tools", b"ard <command> --help"):
        assert heading in help_text
    for alias in ("--help", "-h"):
        assert run(poc, [alias]) == (0, help_text, b"")
    assert run(poc, []) == (1, b"", b"error: expected a command\n\n" + help_text)
    check_help = run(poc, ["check", "--help"])
    assert check_help == run(poc, ["help", "check"])
    assert check_help[0] == 0 and not check_help[2]
    assert b"Usage: ard check" in check_help[1] and b"ard check --all-platforms main.ard" in check_help[1]
    assert b"Dependencies" not in check_help[1]
    assert b"Usage: ard deps fetch" in run(poc, ["deps", "fetch", "--help"])[1]
    code, out, err = run(poc, ["chek"])
    assert code == 1 and not out and b"Did you mean" in err and b"\tcheck\n" in err
    for args in (["--bad=x", "version"], ["--bad=x", "deps", "verify"], ["deps", "--bad=x", "verify"]):
        code, out, err = run(poc, args)
        assert code == 1 and not out and b"before options" in err, (args, code, out, err)
    assert run(poc, ["version"], PATH="") == (0, b"dev\n", b"")
    args = ["format", "--check", GOOD]
    assert run(poc, args) == run(installed, args)
    for tty in ("stdout", "stderr"):
        code, out, err = run(poc, ["help"], tty=tty)
        assert code == 0 and not err and ANSI.sub(b"", out) == help_text
        assert bool(ANSI.search(out)) == (tty == "stdout")
        assert b"\x1b" not in ANSI.sub(b"", out), "non-SGR escape in help"
    code, out, err = run(poc, [], tty="stderr")
    assert code == 1 and not out and ANSI.search(err)

    with tempfile.TemporaryDirectory() as directory:
        def fixture(name, source):
            path = Path(directory) / (name + ".ard")
            path.write_text(source)
            return str(path)

        syntax = fixture("parse-error", 'fn main() {\n  let name =\n}\n')
        warning = fixture("warning", 'fn main() {\n  let (a, b) = (1, 2)\n}\n')
        unresolved = fixture("unresolved", 'use missing/module\nfn main() {}\n')
        variant = fixture("variant", '''#platform(windows)
fn value() Int {
  "wrong type"
}

#platform(unix)
fn value() Int {
  1
}
''')
        valid_variant = fixture("valid-variant", Path(variant).read_text().replace('"wrong type"', "2"))
        broken_project = Path(directory) / "malformed-manifest"
        broken_project.mkdir()
        (broken_project / "ard.toml").write_text("[invalid\n")
        (broken_project / "main.ard").write_text("fn main() {}\n")
        cases = [
            (0, [GOOD]),
            (0, ["--platform", "linux/amd64", GOOD]),
            (0, [GOOD, "--all-platforms"]),
            (0, [GOOD, "--all-platforms", "--all-platforms"]),
            (0, [valid_variant, "--all-platforms"]),
            (0, [warning]),
            (0, [variant, "--platform", "linux/amd64"]),
            (1, [variant, "--platform", "windows/amd64"]),
            (1, [variant, "--all-platforms"]),
            (1, [BAD]),
            (1, [syntax]),
            (1, [syntax, "--all-platforms"]),
            (1, [unresolved]),
            (1, [str(broken_project / "main.ard")]),
            (1, [str(Path(directory) / "missing.ard")]),
            (1, []),
            (1, [""]),
            (1, ["--platform"]),
            (1, ["--platform", "", GOOD]),
            (1, ["--platform", "-x"]),
            (1, ["--platform", "bad", GOOD]),
            (1, ["--platform", "linux/bad", GOOD]),
            (1, ["--platform", "linux/amd64", "--platform", "windows/amd64", GOOD]),
            (1, ["--all-platforms", "--platform", "linux/amd64", GOOD]),
            (1, [GOOD, "extra"]),
            (1, ["--", GOOD]),
            (1, ["-x", GOOD]),
        ]
        for status, args in cases:
            command = ["check", *args]
            actual = run(poc, command)
            expected = run(installed, command)
            # The only change to argument failures is a help hint on stderr.
            hint = b"\nhint: run `ard check --help` for usage and examples\n"
            code, out, err = actual
            assert (code, out, err.removesuffix(hint)) == (
                expected[0], expected[1], expected[2].removesuffix(hint),
            ), (command, actual, expected)
            if args == []:
                assert err.endswith(hint)
            assert code == status and bool(out) == (code == 0), (command, actual)
            assert b"\x1b" not in out + err, (command, actual)
        assert b"warning:" in run(poc, ["check", warning])[2]
        assert b"Checking for windows/amd64" in run(poc, ["check", variant, "--all-platforms"])[2]
        _, _, plain = run(poc, ["check", BAD])
        assert b" --> " in plain and b"^^" in plain
        assert b"error: type errors" not in plain
        for path in (BAD, syntax, warning, valid_variant):
            args = ["check", path]
            if path == valid_variant:
                args.append("--all-platforms")
            plain = run(poc, args)
            assert run(poc, args, tty="stdout") == plain
            code, out, err = run(poc, args, tty="stderr")
            assert (code, out, ANSI.sub(b"", err)) == plain
            assert bool(ANSI.search(err)) == (path != valid_variant)
            assert b"\x1b" not in ANSI.sub(b"", err), "non-SGR escape in diagnostics"
            for env in ({"CI": "true"}, {"NO_COLOR": ""}, {"TERM": "dumb"}):
                assert run(poc, args, tty="stderr", **env) == plain
        for env in ({"CI": "true"}, {"NO_COLOR": ""}, {"TERM": "dumb"}):
            assert run(poc, ["help"], tty="stdout", **env) == (0, help_text, b"")
        assert_no_color_unchanged(poc, Path(directory))
        program = fixture("exit-code", '''use go:fmt
use go:os

fn main() {
  fmt::Println(os::Args.at(1).or("missing argument"))
  fmt::Fprintln(os::Stderr, "stderr")
  os::Exit(7)
}
''')
        assert run(poc, ["run", program, "--help"]) == (7, b"--help\n", b"stderr\n")
        profile = Path(directory) / "check.pprof"
        code, _, _ = run(poc, ["check", BAD], ARD_CPU_PROFILE=str(profile))
        assert code == 1
        with gzip.open(profile, "rb") as result:
            assert result.read(), "profile not finalized after failure"
    print(f"Passed {len(cases)} check parity cases and pipe/PTY stream and color tests.")
    print("Passed Go command delegation and CPU profiling smoke tests.")


def assert_no_color_unchanged(poc, directory):
    # The frontend uses `go env` to select the host platform. Observe the
    # child environment to detect both setting and overwriting NO_COLOR.
    go = directory / "go"
    go.write_text('''#!/bin/sh
printf '%s:%s' "${NO_COLOR+x}" "${NO_COLOR-}" > "$TRACE"
exec "$REAL_GO" "$@"
''')
    go.chmod(0o755)
    trace = directory / "trace"
    real_go = shutil.which("go")
    assert real_go is not None
    env = {"PATH": f"{directory}{os.pathsep}{ENV['PATH']}", "REAL_GO": real_go, "TRACE": str(trace)}
    for policy, expected in (({"CI": "true"}, ":"), ({"NO_COLOR": "custom"}, "x:custom")):
        trace.unlink(missing_ok=True)
        assert run(poc, ["check", GOOD, "--all-platforms"], **(env | policy))[0] == 0
        assert trace.read_text() == expected, (policy, trace.read_text(), expected)


def benchmark(poc, installed):
    count = 80
    binaries = [installed, poc]
    for binary in binaries:
        print(f"{binary}: {Path(binary).stat().st_size:,} bytes")
    for name, args in (("help", ["help"]), ("check", ["check", GOOD])):
        times = {binary: [] for binary in binaries}
        for index in range(-10, count):
            for binary in (binaries if index % 2 else binaries[::-1]):
                start = time.perf_counter_ns()
                subprocess.run(
                    [binary, *args], cwd=ROOT / "compiler", env=ENV,
                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL, check=True,
                )
                elapsed_ms = (time.perf_counter_ns() - start) / 1e6
                if index >= 0:
                    times[binary].append(elapsed_ms)
        for binary, samples in times.items():
            p95 = sorted(samples)[count * 95 // 100 - 1]
            print(f"{name}: {binary} median {statistics.median(samples):.2f} ms, p95 {p95:.2f} ms (n={count})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("poc", nargs="?", type=Path, help="test an existing prototype binary")
    parser.add_argument("--installed", default="/usr/local/bin/ard")
    parser.add_argument("--bench", action="store_true")
    options = parser.parse_args()
    installed = shutil.which(options.installed)
    if installed is None:
        parser.error(f"cannot execute {options.installed!r}")
    options.installed = Path(installed).resolve()
    if options.poc is not None:
        binary = options.poc.resolve()
        smoke(binary, options.installed)
        if options.bench:
            benchmark(binary, options.installed)
    else:
        # A fresh executable built by the installed compiler should work even
        # though it links frontend APIs newer than the bootstrap executable.
        with tempfile.TemporaryDirectory(prefix="ard-cli-smoke-") as directory:
            binary = Path(directory) / "ard"
            source = Path(__file__).with_name("main.ard").resolve()
            subprocess.run(
                [options.installed, "build", source, "--release", "--out", binary],
                cwd=ROOT / "compiler", env=ENV | {"CGO_ENABLED": "0"}, check=True,
                timeout=180,
            )
            smoke(binary, options.installed)
            if options.bench:
                benchmark(binary, options.installed)
