package runtime

import (
	"strings"
	"testing"
)

func TestStrAtMatchesRuneSlice(t *testing.T) {
	inputs := []string{
		"",
		"hello",
		"hé",
		"日本語テスト",
		"a😀b🚀c",
		"bad\xff\xfeutf8ok",
	}
	for _, s := range inputs {
		runes := []rune(s)
		for i := -1; i <= len(s)+1; i++ {
			gotR, gotOK := StrAt(s, i)
			wantOK := i >= 0 && i < len(runes)
			var wantR rune
			if wantOK {
				wantR = runes[i]
			}
			if gotOK != wantOK || gotR != wantR {
				t.Fatalf("StrAt(%q, %d) = (%q, %v), want (%q, %v)", s, i, gotR, gotOK, wantR, wantOK)
			}
		}
	}
}

func BenchmarkStrAt(b *testing.B) {
	longASCII := strings.Repeat("abcdefghij", 400) // 4 KB
	cases := []struct {
		name  string
		s     string
		index int
	}{
		{name: "ascii_start_4kb", s: longASCII, index: 1},
		{name: "ascii_mid_4kb", s: longASCII, index: 2000},
		{name: "ascii_oob_4kb", s: longASCII, index: 5000},
		{name: "utf8_short", s: "héllo wörld", index: 6},
	}
	for _, tc := range cases {
		b.Run("StrAt/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				r, ok := StrAt(tc.s, tc.index)
				_ = r
				_ = ok
			}
		})
		b.Run("RuneSlice/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				runes := []rune(tc.s)
				var r rune
				ok := tc.index >= 0 && tc.index < len(runes)
				if ok {
					r = runes[tc.index]
				}
				_ = r
				_ = ok
			}
		})
	}
}
