package checker_test

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestTargetModules(t *testing.T) {
	const clock = `fn ticks() Int {
  42
}
`
	runtime := &checker.GoPackage{
		Path:      "ard/rt",
		TypesName: "rt",
		Functions: map[string]*checker.FunctionDef{
			"ticks": {Name: "ticks", ReturnType: checker.Int, ForeignResultShape: checker.ForeignResultDirect},
		},
	}
	tests := []struct {
		name    string
		modules map[string]string
		runtime *checker.GoPackage
		source  string
		want    string
	}{
		{
			name:    "a module the target supplies",
			modules: map[string]string{"ard/clock": clock},
			source:  "use ard/clock\n\nfn main() Int {\n  clock::ticks()\n}\n",
		},
		{
			name:    "takes the place of a shared module of the same path",
			modules: map[string]string{"ard/map": clock},
			source:  "use ard/map\n\nfn main() Int {\n  map::ticks()\n}\n",
		},
		{
			name:    "a shared module the target does not supply",
			modules: map[string]string{"ard/clock": clock},
			source:  "use ard/map\n\nfn main() [Str: Int] {\n  map::new()\n}\n",
		},
		{
			name:   "no such module without the target's",
			source: "use ard/clock\n\nfn main() Int {\n  clock::ticks()\n}\n",
			want:   "clock",
		},
		{
			name:    "a fault in the module is reported",
			modules: map[string]string{"ard/clock": "fn ticks() Int {\n  \"late\"\n}\n"},
			source:  "use ard/clock\n\nfn main() Int {\n  clock::ticks()\n}\n",
			want:    "Type mismatch",
		},
		{
			name:    "a module that does not parse is reported",
			modules: map[string]string{"ard/clock": "fn ticks( Int {\n"},
			source:  "use ard/clock\n\nfn main() Int {\n  1\n}\n",
			want:    "Expected",
		},
		{
			name:    "a module of the target reaches the target's runtime",
			modules: map[string]string{"ard/clock": "use ard/rt\n\nfn ticks() Int {\n  rt::ticks()\n}\n"},
			runtime: runtime,
			source:  "use ard/clock\n\nfn main() Int {\n  clock::ticks()\n}\n",
		},
		{
			name:    "a program does not reach the target's runtime",
			modules: map[string]string{"ard/clock": clock},
			runtime: runtime,
			source:  "use ard/rt\n\nfn main() Int {\n  rt::ticks()\n}\n",
			want:    "ard/rt",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed := parse.Parse([]byte(tt.source), "main.ard")
			if len(parsed.Errors) > 0 {
				t.Fatalf("parse errors: %v", parsed.Errors)
			}
			options := checker.CheckOptions{}
			if tt.modules != nil {
				options.TargetModules = checker.NewTargetModules(tt.modules, tt.runtime)
			}
			c := checker.New("main.ard", parsed.Program, nil, options)
			c.Check()
			diagnostics := c.Diagnostics()
			if tt.want == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected diagnostics: %v", diagnostics)
				}
				return
			}
			if len(diagnostics) == 0 || !strings.Contains(diagnostics[0].Message, tt.want) {
				t.Fatalf("diagnostics = %v, want one mentioning %q", diagnostics, tt.want)
			}
		})
	}
}
