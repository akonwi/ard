package formatter

import (
	"testing"
)

func TestFormatKeepsCImports(t *testing.T) {
	input := "use c:ffi/host\nuse c:sqlite3 as sql\n\nfn main() {\n  host::nt_quit()\n  sql::sqlite3_shutdown()\n}\n"
	formatted, err := Format([]byte(input), "test.ard")
	if err != nil {
		t.Fatal(err)
	}
	if string(formatted) != input {
		t.Fatalf("Format changed C imports:\n%s", formatted)
	}
}
