package parse

import "testing"

func TestDumpTokens(t *testing.T) {
	got := DumpTokens([]byte("let s = `a{x}b`\n'\\n' \"q{1}\" use ard/io\n§"))
	want := `1:1 let ""
1:5 identifier "s"
1:7 equal ""
1:9 string "a" form=1 end=1:10
1:11 expr_open "" len=1
1:12 identifier "x"
1:13 expr_close "" len=1
1:14 string "b" form=1 end=1:15
1:16 new_line ""
2:1 rune "\n" len=4
2:6 string "q" end=2:7
2:8 expr_open ""
2:9 number "1"
2:10 expr_close "" len=1
2:11 string "" end=2:11
2:13 use ""
2:17 path "ard/io"
2:23 new_line ""
0:0 eof ""
error [3:1]-[3:2] "Unexpected character '§'"
`
	if got != want {
		t.Fatalf("DumpTokens =\n%s\nwant\n%s", got, want)
	}
}
