#!/bin/bash
# Runs a Windows program under Wine, for testing what the native target
# builds for Windows on a machine that is not one.
#
#   wine-run.sh program.exe [arguments ...]
#
# The program's input, output and exit status are the program's, and it is
# given every variable of the environment whose name starts with ARD_. It
# runs in the directory this is run in.
#
# With ARD_WINE_CONTAINER set, Wine is run in the container of that name
# with Apple's `container`, for a Mac, where Wine itself does not run
# programs for the processors Ard builds for. The program is copied in and
# runs in a directory of its own there, which is removed afterwards.
#
# The native tests use this when ARD_WINDOWS_RUNNER names it:
#
#   ARD_WINDOWS_RUNNER=$PWD/scripts/wine-run.sh go test ./native -run Windows
#
# Two things about the Wine it was written against, 10.0:
#
# For x86-64 on an Apple processor, Wine runs under Rosetta, which cannot
# hand Wine a fault. A program that has the system grow a stack ends there,
# so the test of that is left out with ARD_WINDOWS_SKIP=stacks, and is run
# for arm64 (ARD_WINDOWS_ARCH=arm64), which needs no Rosetta.
#
# For arm64, Wine 10.0 ends a program with a fault of its own when the
# program exits while another of its threads is running: it reads the wrong
# field in user_mode_abort_thread (0x110 for 0x118). Later versions have it
# right. A program in C with a spinning thread shows it every time.
set -u
exe=$1
shift

export WINEDEBUG=${WINEDEBUG:--all}
passed=()
while IFS='=' read -r name value; do
  case $name in
  ARD_WINE_* | ARD_WINDOWS_RUNNER) ;;
  ARD_*) passed+=("$name=$value") ;;
  esac
done < <(env)

if [ -z "${ARD_WINE_CONTAINER:-}" ]; then
  exec env "${passed[@]+"${passed[@]}"}" wine "$exe" "$@"
fi

dir=/tmp/ard-wine/$$-$RANDOM
quoted=""
# Each word goes through a shell on the way in, quoted so that it arrives as
# it is, whatever letters are in it.
quote="'"
escaped="'\\''"
for word in "${passed[@]+"${passed[@]}"}" wine program.exe "$@"; do quoted+=" '${word//$quote/$escaped}'"; done
# Wine's server is kept running between programs. Left to itself it ends
# a few seconds after the last one, and a program that starts as it ends
# fails to.
container exec "$ARD_WINE_CONTAINER" sh -c "mkdir -p $dir && ${ARD_WINE_PREFIX:+WINEPREFIX=$ARD_WINE_PREFIX }wineserver -p 2> /dev/null; true" || exit 125
container cp "$exe" "$ARD_WINE_CONTAINER:$dir/program.exe" > /dev/null || exit 125
# Wine says a few things of its own on the error output before the program
# has said anything. They are kept apart and left out.
noise='^$\|rosetta error\|XDG_RUNTIME_DIR\|wine32 is missing\|multiarch needs\|dpkg --add-architecture\|apt-get install wine32'
# The program is handed this one's input only when there is some: a pipe or
# a file. `container` keeps a pipe of its own open for good after each run
# that it is asked to pass input to, and a Mac with thousands of those
# gives every new pipe room for 512 bytes.
if [ -p /dev/stdin ] || [ -f /dev/stdin ]; then
  input=(container exec -i "$ARD_WINE_CONTAINER")
  from=""
else
  input=(container exec "$ARD_WINE_CONTAINER")
  from="< /dev/null"
fi
# Wine writes a file's name in the bytes of the locale, and a container has
# none set unless it is given one.
"${input[@]}" bash -c "cd $dir && env LC_ALL=${ARD_WINE_LOCALE:-C.UTF-8} WINEDEBUG=$WINEDEBUG ${ARD_WINE_PREFIX:+WINEPREFIX=$ARD_WINE_PREFIX}$quoted 2> $dir.err $from
status=\$?
grep -v '$noise' $dir.err >&2
cd / && rm -rf $dir $dir.err
exit \$status"
