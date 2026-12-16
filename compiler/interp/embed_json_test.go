package interp_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

const jsonScript = `use go:json
struct Match {
  #json(name: "line_no")
  line: Int,
  #json(omit: none)
  note: Str?,
  #json(skip: true)
  internal: Int,
}
struct Answer { matches: [Match] }
fn normalize(input: Str) Str!Str {
  match json::decode<Answer>(input) {
    ok(value) => Result::ok(json::encode(value)),
    err(problem) => Result::err(problem),
  }
}
fn size(input: Str) Str { json::encode(input) }`

func TestEmbedStrictJSON(t *testing.T) {
	e := interp.NewEngine(interp.WithStdlib("json"))
	p, err := e.Compile("json.ard", jsonScript)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, want string
		ok                bool
	}{
		{"rename and omit", `{"matches":[{"line_no":3},{"line_no":4,"note":""}]}`, `{"matches":[{"line_no":3},{"line_no":4,"note":""}]}`, true},
		{"missing", `{"matches":[{"line_no":3},{"line_no":4},{}]}`, "$.matches[2].line_no: missing", false},
		{"unknown", `{"matches":[{"line_no":3,"line":3}]}`, "$.matches[0].line", false},
		{"duplicate", `{"matches":[{"line_no":3,"line_no":4}]}`, "$.matches[0].line_no", false},
		{"wrong type", `{"matches":[{"line_no":"3"}]}`, "$.matches[0].line_no", false},
		{"null required", `{"matches":[{"line_no":null}]}`, "$.matches[0].line_no", false},
		{"trailing", `{"matches":[]} true`, "$:", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := p.Call1[string, interp.Result[string, string]](t.Context(), "normalize", tc.input)
			if err != nil || got.Ok != tc.ok || (got.Ok && got.Value != tc.want) || (!got.Ok && !strings.Contains(got.Err, tc.want)) {
				t.Fatalf("result = %+v, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestEmbedJSONLimits(t *testing.T) {
	p, err := interp.NewEngine(interp.WithStdlib("json")).Compile("json.ard", jsonScript)
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat(" ", 1<<20+1)
	if got, err := p.Call1[string, interp.Result[string, string]](t.Context(), "normalize", large); err != nil || got.Ok || !strings.Contains(got.Err, "exceeds") {
		t.Fatalf("decode limit = %+v, %v", got, err)
	}
	if _, err := p.Call1[string, string](t.Context(), "size", large); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("encode limit = %v", err)
	}
	p, err = interp.NewEngine(interp.WithStdlib("json"), interp.WithStepLimit(30)).Compile("json.ard", jsonScript)
	if err != nil {
		t.Fatal(err)
	}
	input := `{"matches":[` + strings.Repeat(`{"line_no":1},`, 100) + `{"line_no":1}]}`
	if got, err := p.Call1[string, interp.Result[string, string]](t.Context(), "normalize", input); !errors.Is(err, interp.ErrStepLimit) {
		t.Fatalf("decode work escaped budget: %+v, %v", got, err)
	}
	if _, err := p.Call1[string, string](t.Context(), "size", strings.Repeat("a", 32768)); !errors.Is(err, interp.ErrStepLimit) {
		t.Fatalf("encode work escaped budget: %v", err)
	}
}

func TestEmbedJSONOptInAndSchemaValidation(t *testing.T) {
	if p, err := interp.NewEngine().Compile("json.ard", jsonScript); p != nil || err == nil {
		t.Fatalf("non-opt-in: %v, %v", p, err)
	}
	e := interp.NewEngine(interp.WithStdlib("json"))
	if err := e.RegisterPackage("json", interp.Package{}); err == nil {
		t.Fatal("allowed shadowing virtual package")
	}
	e2 := interp.NewEngine(interp.WithStdlib("strings"))
	if err := e2.RegisterPackage("json", interp.Package{}); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{
		`fn bad() Bool { json::decode("true").or(false) }`,
		`fn bad() { json::decode<Int!Str>("1") }`,
		`fn bad() Str { json::encode([1: true]) }`,
	} {
		if p, err := e.Compile("json.ard", "use go:json\n"+source); p != nil || err == nil {
			t.Fatalf("invalid schema accepted: %v", source)
		}
	}
}
