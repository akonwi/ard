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
		// owned are the modules supplied only to a program that turns the
		// collector off, and singleOwner says the program is one.
		owned       map[string]string
		singleOwner bool
		runtime     *checker.GoPackage
		source      string
		want        string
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
		{
			name: "a module of the target imports another",
			modules: map[string]string{
				"ard/clock": clock,
				"ard/watch": "use ard/clock\n\nfn seconds() Int {\n  clock::ticks()\n}\n",
			},
			source: "use ard/clock\nuse ard/watch\n\nfn main() Int {\n  clock::ticks() + watch::seconds()\n}\n",
		},
		{
			name: "modules of the target that import each other are reported",
			modules: map[string]string{
				"ard/clock": "use ard/watch\n\nfn ticks() Int {\n  watch::seconds()\n}\n",
				"ard/watch": "use ard/clock\n\nfn seconds() Int {\n  clock::ticks()\n}\n",
			},
			source: "use ard/clock\n\nfn main() Int {\n  clock::ticks()\n}\n",
			want:   "imports itself through another",
		},
		{
			name:        "a module supplied to a program without the collector",
			modules:     map[string]string{},
			owned:       map[string]string{"ard/map": clock},
			singleOwner: true,
			source:      "use ard/map\n\nfn main() Int {\n  map::ticks()\n}\n",
		},
		{
			name:    "is not supplied to a program with the collector",
			modules: map[string]string{},
			owned:   map[string]string{"ard/map": clock},
			source:  "use ard/map\n\nfn main() [Str: Int] {\n  map::new()\n}\n",
		},
		{
			name:        "takes the place of the one the target supplies otherwise",
			modules:     map[string]string{"ard/clock": "fn ticks() Str {\n  \"late\"\n}\n"},
			owned:       map[string]string{"ard/clock": clock},
			singleOwner: true,
			source:      "use ard/clock\n\nfn main() Int {\n  clock::ticks()\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed := parse.Parse([]byte(tt.source), "main.ard")
			if len(parsed.Errors) > 0 {
				t.Fatalf("parse errors: %v", parsed.Errors)
			}
			options := checker.CheckOptions{SingleOwnerValues: tt.singleOwner}
			if tt.modules != nil {
				options.TargetModules = checker.NewTargetModules(tt.modules, tt.runtime).WithoutCollector(tt.owned)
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
