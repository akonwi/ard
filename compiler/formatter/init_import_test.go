package formatter

import "testing"

func TestFormatKeepsImportsForInitFunctions(t *testing.T) {
	input := "use app/setup as _\nuse app/unused\nuse app/register as _\n\n#init\nfn lock() {}\n\nfn main() {}\n"
	want := "use app/register as _\nuse app/setup as _\n\n#init\nfn lock() {}\n\nfn main() {}\n"
	formatted, err := Format([]byte(input), "test.ard")
	if err != nil {
		t.Fatal(err)
	}
	if string(formatted) != want {
		t.Fatalf("Format =\n%s\nwant\n%s", formatted, want)
	}
}
