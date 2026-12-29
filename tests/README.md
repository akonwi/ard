# Shared fixtures

Tests that any implementation of the Ard compiler can pass (ADR 0095). Each
fixture is an Ard source file. The runner copies it into a temporary
directory, runs an `ard` binary on it, and compares the result with the
`.expected` file beside it.

| Directory | Command | Compared |
|---|---|---|
| `fixtures/format/` | `ard format <file>` | exit code, stdout, stderr, and the file afterwards if it changed |
| `fixtures/check/` | `ard check <file>` | exit code, stdout, stderr |
| `fixtures/run/` | `ard run <file>` | exit code, stdout |

A fixture with no `.expected` file expects exit code 0 and no output.

## Running

From the repository root, with a built `ard`:

```sh
ard build tests/runner/main.ard --out /tmp/fixtures
/tmp/fixtures --ard path/to/ard                     # every fixture
/tmp/fixtures --ard path/to/ard tests/fixtures/check  # one directory
/tmp/fixtures --ard path/to/ard --update            # rewrite .expected files
```

`--jobs` sets how many fixtures run at once (one per CPU by default), and
`--timeout` how long one may take (`2m` by default).

## Adding a fixture

Add the source file under the directory for its command, run the runner with
`--update` on it, and read the `.expected` file it writes before committing.
A fixture must not depend on anything outside its file, and its output must
be the same on every run and every platform.

The first fixtures were converted from the Go tests in `compiler/`: each
directory is named after the Go test the sources came from.

# Comparing the Ard and Go implementations

While a stage of the compiler exists in both Go and Ard (ADR 0095),
`tests/differential` runs both on every `.ard` file under the given paths
and reports the first place each file's results differ. It compares tokens
today; syntax trees, parse errors and formatting follow as they are ported.

From the repository root, with an `ard` built from this checkout:

```sh
(cd tests/differential && ard build main.ard --out /tmp/differential)
/tmp/differential .                     # every .ard file in the repository
/tmp/differential ../cooper ../nanotech  # other projects
/tmp/differential --bench ../cooper     # time both lexers (performance gate)
```

`--bench` reports the median time of a pass over the files for each
implementation, alternating between them, and the allocations of one pass.
