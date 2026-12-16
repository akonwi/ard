package interp_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestEmbedContextCallback(t *testing.T) {
	type contextKey struct{}
	entered := make(chan any, 1)
	e := interp.NewEngine()
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Wait": func(ctx context.Context, label string) error {
			entered <- [2]any{ctx.Value(contextKey{}), label}
			<-ctx.Done()
			return ctx.Err()
		},
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("context.ard", `use go:host/tools
fn wait() Void!Error { tools::Wait("called") }`)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), contextKey{}, "caller"))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Call0[interp.Result[struct{}, error]](ctx, "wait")
		done <- err
	}()
	select {
	case v := <-entered:
		if v != ([2]any{"caller", "called"}) {
			t.Fatalf("callback context/args = %v", v)
		}
	case err := <-done:
		t.Fatalf("call ended before entering callback: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("call error = %v", err)
	}
}

type boundaryAnswer struct {
	Rows  []map[string]interp.Maybe[int] `json:"rows"`
	Title string                         `json:"title"`
}

func TestEmbedTypedArdRecord(t *testing.T) {
	e := interp.NewEngine()
	calls := 0
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Record": func() { calls++ },
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("answer.ard", `use go:host/tools
struct Answer {
  #json(name: "rows")
  data: [[Str: Int?]],
  title: Str,
}
fn answer() Answer {
  tools::Record()
  Answer { title: "read", data: [["a": Maybe::new(1), "b": Maybe::new<Int>()]] }
}
fn echo(value: Answer) Answer { value }`)
	if err != nil {
		t.Fatal(err)
	}
	type wrong struct {
		Rows  []map[string]interp.Maybe[string] `json:"rows"`
		Title string                            `json:"title"`
	}
	if _, err := p.Call0[wrong](t.Context(), "answer"); err == nil || calls != 0 {
		t.Fatalf("incompatible result: %v, %d calls", err, calls)
	}
	got, err := p.Call0[boundaryAnswer](t.Context(), "answer")
	if err != nil || got.Title != "read" || len(got.Rows) != 1 || got.Rows[0]["a"] != (interp.Maybe[int]{Value: 1, Some: true}) || got.Rows[0]["b"].Some {
		t.Fatalf("answer = %+v, %v", got, err)
	}
	echo, err := p.Call1[boundaryAnswer, boundaryAnswer](t.Context(), "echo", got)
	if err != nil || !reflect.DeepEqual(echo, got) {
		t.Fatalf("echo = %+v, %v", echo, err)
	}
	echo.Rows[0]["c"] = interp.Maybe[int]{Value: 2, Some: true}
	if _, aliased := got.Rows[0]["c"]; aliased {
		t.Fatal("return aliases input map")
	}
}

type HostMatch struct {
	Text   string `json:"text"`
	Line   int    `json:"line_no"`
	Secret string `json:"-"`
}

func TestEmbedNamedHostRecords(t *testing.T) {
	e := interp.NewEngine()
	original := []map[string]HostMatch{{"x": {"content", 7, "hidden"}}}
	calls := 0
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Search": func() ([]map[string]HostMatch, error) { calls++; return original, nil },
		"Use": func(v interp.Maybe[interp.Result[HostMatch, string]]) (HostMatch, bool) {
			calls++
			return v.Value.Value, v.Some && v.Value.Ok
		},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`tools::Use(Maybe::new(Result::ok(m))).or(m).missing`,
		`tools::Use(Maybe::new(Result::ok(m.line_no)))`,
		`tools::Use(Maybe::new(Result::ok(m))).or(m).Secret`,
	} {
		p, err := e.Compile("bad.ard", `use go:host/tools
fn run(m: tools::HostMatch) {
  tools::Search()
  `+body+`
}`)
		if err == nil || p != nil || calls != 0 {
			t.Fatalf("%s: %p, %v, %d calls", body, p, err, calls)
		}
	}
	p, err := e.Compile("tools.ard", `use go:host/tools
fn run() [[Str: tools::HostMatch]] {
  let m = tools::HostMatch { line_no: 8, text: "built" }
  let selected = tools::Use(Maybe::new(Result::ok(m))).or(m)
  let rows = tools::Search().or([])
  [rows.at(0).or([:]), ["y": selected]]
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[[]map[string]HostMatch](t.Context(), "run")
	if err != nil || len(got) != 2 || got[0]["x"] != (HostMatch{Text: "content", Line: 7}) || got[1]["y"] != (HostMatch{Text: "built", Line: 8}) || calls != 2 {
		t.Fatalf("result = %+v, %v; %d calls", got, err, calls)
	}
	delete(got[0], "x")
	if original[0]["x"].Secret != "hidden" {
		t.Fatal("result aliases Go source")
	}
}

type HostTree struct{ Children []HostTree }

type SchemaOnly struct {
	Items []string `json:"items"`
}

func TestEmbedSchemaOnlyAndRecursiveRecords(t *testing.T) {
	e := interp.NewEngine()
	if err := e.RegisterPackageWithTypes("host/model", interp.Package{}, reflect.TypeFor[HostTree]()); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Fatalf("recursive schema: %v", err)
	}
	if err := e.RegisterPackageWithTypes("host/model", interp.Package{}, reflect.TypeFor[SchemaOnly]()); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("schema.ard", `use go:host/model as data
fn echo(x: data::SchemaOnly) data::SchemaOnly { x }`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call1[SchemaOnly, SchemaOnly](t.Context(), "echo", SchemaOnly{})
	if err != nil || got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("nil normalizes to empty, got %+v, %v", got, err)
	}
	type wrong SchemaOnly
	if _, err := p.Call1[wrong, SchemaOnly](t.Context(), "echo", wrong{}); err == nil {
		t.Fatal("different Go type of the same shape was accepted for a registered type")
	}
}

func TestEmbedNilHostErrorRoundTrip(t *testing.T) {
	e := interp.NewEngine()
	if err := e.RegisterPackage("host/err", interp.Package{Funcs: map[string]any{
		"IsNil": func(e error) bool { return e == nil },
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("error.ard", `use go:host/err
fn nil_error(e: Error) Bool { err::IsNil(e) }`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value error
		want  bool
	}{{nil, true}, {errors.New(""), false}} {
		got, err := p.Call1[error, bool](t.Context(), "nil_error", tc.value)
		if err != nil || got != tc.want {
			t.Fatalf("nil_error(%#v) = %t, %v; want %t", tc.value, got, err, tc.want)
		}
	}
}

func TestEmbedSchemaDepthDoesNotDependOnRegistrationOrder(t *testing.T) {
	typ := reflect.TypeFor[int]()
	bind := func(result reflect.Type) any {
		return reflect.MakeFunc(reflect.FuncOf(nil, []reflect.Type{result}, false), func([]reflect.Value) []reflect.Value { panic("not called") }).Interface()
	}
	for i := 0; i < 127; i++ {
		typ = reflect.SliceOf(typ)
	}
	e := interp.NewEngine()
	if err := e.RegisterPackage("host/deep", interp.Package{Funcs: map[string]any{"A": bind(typ), "B": bind(reflect.SliceOf(typ))}}); err == nil || !strings.Contains(err.Error(), "too-deep") {
		t.Fatalf("deep schema: %v", err)
	}
}
