package gotarget

import "testing"

// strOpsProgram uses the methods of Str that change case, split, repeat,
// trim and find, with Str::join and writing text into a list of bytes. It
// panics where a result is wrong, so it can be run as it is on any target.
const strOpsProgram = `
fn check(what: Str, got: Str, want: Str) {
  if got != want {
    panic("{what}: got [{got}], want [{want}]")
  }
}

fn shown(parts: [Str]) Str {
  mut out = "{parts.size()}:"
  for part in parts {
    out = "{out}<{part}>"
  }
  out
}

fn place(at: Int?) Str {
  match at {
    found => "{found}",
    _ => "none",
  }
}

fn main() {
  check("lower case", "Hello, WORLD 42".to_lower(), "hello, world 42")
  check("upper case", "Hello, world 42".to_upper(), "HELLO, WORLD 42")
  check("case beyond ASCII", "ÀÉÎõü Ω".to_lower(), "àéîõü ω")
  check("upper case beyond ASCII", "àéîõü ω".to_upper(), "ÀÉÎÕÜ Ω")
  check("case of nothing", "".to_lower(), "")

  check("split", shown(Str::split("a,b,c", ",")), "3:<a><b><c>")
  check("split keeps what is empty", shown(Str::split(",a,,b,", ",")), "5:<><a><><b><>")
  check("split with nothing to find", shown(Str::split("abc", ",")), "1:<abc>")
  check("split by a longer separator", shown(Str::split("one--two--three", "--")), "3:<one><two><three>")
  check("split nothing", shown(Str::split("", ",")), "1:<>")
  check("split into characters", shown(Str::split("aé✓", "")), "3:<a><é><✓>")

  check("repeat", "ab".repeat(3), "ababab")
  check("repeat none", "ab".repeat(0), "")
  check("repeat nothing", "".repeat(5), "")

  check("a prefix taken off", "/usr/bin".trim_prefix("/"), "usr/bin")
  check("a prefix that is not there", "usr/bin".trim_prefix("/"), "usr/bin")
  check("a prefix taken off once", "//usr".trim_prefix("/"), "/usr")
  check("a suffix taken off", "main.ard".trim_suffix(".ard"), "main")
  check("a suffix that is not there", "main.go".trim_suffix(".ard"), "main.go")
  check("the whole of it", "abc".trim_prefix("abc"), "")

  check("space off both ends", " \t text \n ".trim(), "text")
  check("space that is not a space character", "\u00a0text\u3000".trim(), "text")
  check("space off the start", "  \t text  ".trim_start(), "text  ")
  check("space off the end", "  text \n ".trim_end(), "  text")
  check("nothing but space", "   ".trim_start(), "")

  check("where it is", place("key=value".index_of("=")), "3")
  check("where it first is", place("a=b=c".index_of("=")), "1")
  check("where it last is", place("a=b=c".last_index_of("=")), "3")
  check("where it is not", place("abc".index_of("=")), "none")
  check("where it last is not", place("abc".last_index_of("=")), "none")
  check("where nothing is", "{place("abc".index_of(""))} {place("abc".last_index_of(""))}", "0 3")
  check("a place counted in bytes", place("é=1".index_of("=")), "2")
  let line = "name=Ada Lovelace"
  check("a place to cut at", line.slice(0, line.index_of("=").or(0)).or(""), "name")

  check("joined", Str::join(["a", "b", "c"], ", "), "a, b, c")
  check("one to join", Str::join(["a"], ", "), "a")
  check("none to join", Str::join([], ", "), "")
  check("joined with nothing between", Str::join(["a", "b"], ""), "ab")
  check("split and joined", Str::join(Str::split("a b c", " "), "-"), "a-b-c")

  let out: &mut [Byte] = &mut []
  out.write("<p>")
  out.write("")
  out.write("héllo")
  out.push(33)
  out.write("</p>")
  check("text written into bytes", Str::from(out.*), "<p>héllo!</p>")
  check("the bytes written", "{out.size()}", "14")
}
`

func TestStrOps(t *testing.T) {
	program := lowerSource(t, strOpsProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
