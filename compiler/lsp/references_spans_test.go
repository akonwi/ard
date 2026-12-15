package lsp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func TestProjectArdFilesDoesNotSilentlyTruncate(t *testing.T) {
	root := t.TempDir()
	const total = 2001
	for i := range total {
		path := filepath.Join(root, fmt.Sprintf("module-%04d.ard", i))
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	files, err := projectArdFiles(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(files); got != total {
		t.Fatalf("project files = %d, want %d", got, total)
	}
	if _, err := projectArdFiles(context.Background(), filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing project root did not return a traversal error")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := projectArdFiles(canceled, root); err == nil {
		t.Fatal("canceled traversal did not return an error")
	}
}

// TestReferencesModuleValueFromDefinition covers TargetValue kind derivation
// when the query starts at the module-level value's definition.
func TestReferencesModuleValueFromDefinition(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	valuesSource := "let api_name = \"ranger\"\n"
	valuesPath := filepath.Join(root, "values.ard")
	os.WriteFile(valuesPath, []byte(valuesSource), 0o644)
	routesSource := "use proj/values\n\nfn main() Str {\n  values::api_name\n}\n"
	routesPath := filepath.Join(root, "routes.ard")
	os.WriteFile(routesPath, []byte(routesSource), 0o644)

	srv := NewServer()
	docURI := uri.File(valuesPath)
	srv.cache.Open(docURI, "ard", 1, valuesSource)
	refs, err := srv.referencesFromSpans(context.Background(), docURI, protocol.Position{Line: 0, Character: 5}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("expected def + cross-file use, got %d: %#v", len(refs), refs)
	}
}

// TestRenameFromSpansRejectsInvalidNames guards newName validation.
func TestRenameFromSpansRejectsInvalidNames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.ard")
	source := "fn main() {\n  let count = 1\n  let x = count\n}\n"
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	if edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 2, Character: 11}, "1 bad name!"); err != nil {
		t.Fatal(err)
	} else if edit != nil {
		t.Fatal("invalid identifier accepted")
	}
	if edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 2, Character: 11}, "count"); err != nil {
		t.Fatal(err)
	} else if edit != nil {
		t.Fatal("no-op rename produced edits")
	}
	edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 2, Character: 11}, "total")
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil || len(edit.Changes[docURI]) != 2 {
		t.Fatalf("expected 2 edits for local rename, got %#v", edit)
	}
}

// TestRenameFromSpansNominalSameFile renames a function and its call sites
// within one file, with the declaration edit covering only the identifier.
func TestRenameFromSpansNominalSameFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.ard")
	source := "fn helper() Int {\n  1\n}\n\nfn main() {\n  let x = helper()\n}\n"
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 5, Character: 11}, "renamed")
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil {
		t.Fatal("expected rename edit")
	}
	edits := edit.Changes[docURI]
	if len(edits) != 2 {
		t.Fatalf("expected declaration + call edits, got %#v", edits)
	}
	if edits[0].Range.Start.Line != 0 || edits[0].Range.Start.Character != 3 {
		t.Fatalf("declaration edit should target the identifier, got %#v", edits[0].Range)
	}
}

// TestCompletionImportedStructMethods guards cross-module method completion:
// imported structs keep methods in the defining module's program.
func TestCompletionImportedStructMethods(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	os.WriteFile(filepath.Join(root, "boxes.ard"), []byte("struct Box {\n  item: Int,\n}\n\nimpl Box {\n  fn get() Int {\n    self.item\n  }\n}\n"), 0o644)
	source := "use proj/boxes\n\nfn main(box: boxes::Box) {\n  box.\n}\n"
	path := filepath.Join(root, "main.ard")
	os.WriteFile(path, []byte(source), 0o644)

	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)
	items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 3, Character: 6})

	var haveField, haveMethod bool
	for _, item := range items {
		if item.Label == "item" {
			haveField = true
		}
		if item.Label == "get" {
			haveMethod = true
		}
	}
	if !haveField {
		t.Fatalf("field 'item' missing from completions: %#v", items)
	}
	if !haveMethod {
		t.Fatalf("method 'get' missing from completions (cross-module side table): %#v", items)
	}
}

func TestCompletionMaybeFieldsInTryAndMatch(t *testing.T) {
	complete := func(t *testing.T, marked string) []protocol.CompletionItem {
		t.Helper()
		cursor := strings.Index(marked, "|")
		if cursor < 0 {
			t.Fatal("completion source is missing cursor marker")
		}
		source := marked[:cursor] + marked[cursor+1:]
		before := marked[:cursor]
		line := strings.Count(before, "\n")
		lineStart := strings.LastIndex(before, "\n") + 1
		character := len(before) - lineStart
		path := filepath.Join(t.TempDir(), "test.ard")
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := NewServer()
		docURI := uri.File(path)
		srv.cache.Open(docURI, "ard", 1, source)
		return srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: uint32(line), Character: uint32(character)})
	}
	has := func(items []protocol.CompletionItem, label string) bool {
		for _, item := range items {
			if item.Label == label {
				return true
			}
		}
		return false
	}

	declarations := `struct Profile {
  nickname: Str?,
  age: Int,
}

struct User {
  profile: Profile?,
  primary: Profile,
}

impl Profile {
  fn summarize() Str { "profile" }
}
`

	t.Run("try suggests contained fields and Maybe methods", func(t *testing.T) {
		items := complete(t, declarations+`
fn display(user: User?) Str {
  try user.| -> _ { "missing" }
}
`)
		for _, label := range []string{"profile", "primary", "is_some"} {
			if !has(items, label) {
				t.Fatalf("completion %q missing: %#v", label, items)
			}
		}
	})

	t.Run("match suggests contained fields", func(t *testing.T) {
		items := complete(t, declarations+`
fn display(user: User?) Str {
  match user.| {
    value => "present",
    _ => "missing",
  }
}
`)
		for _, label := range []string{"profile", "primary", "is_some"} {
			if !has(items, label) {
				t.Fatalf("completion %q missing: %#v", label, items)
			}
		}
	})

	t.Run("nested chain suggests the next contained fields", func(t *testing.T) {
		items := complete(t, declarations+`
fn display(user: User?) Str {
  match user.profile.| {
    value => "present",
    _ => "missing",
  }
}
`)
		for _, label := range []string{"nickname", "age", "is_some"} {
			if !has(items, label) {
				t.Fatalf("completion %q missing: %#v", label, items)
			}
		}
		if has(items, "summarize") {
			t.Fatalf("unsupported contained method was suggested: %#v", items)
		}
	})

	t.Run("specialized generic fields use concrete types", func(t *testing.T) {
		items := complete(t, `struct Box<$T> {
  value: $T,
}

fn display(box: Box<Str>?) Str {
  match box.| {
    value => value,
    _ => "missing",
  }
}
`)
		item, ok := completionItemByLabel(items, "value")
		if !ok {
			t.Fatalf("specialized field missing: %#v", items)
		}
		if item.Detail != "Str" {
			t.Fatalf("specialized field detail = %q, want Str", item.Detail)
		}
	})

	t.Run("ordinary access does not suggest contextual fields", func(t *testing.T) {
		items := complete(t, declarations+`
fn invalid(user: User?) {
  let value = user.|
}
`)
		if has(items, "profile") || has(items, "primary") {
			t.Fatalf("ordinary Maybe access suggested contextual fields: %#v", items)
		}
		if !has(items, "is_some") {
			t.Fatalf("ordinary Maybe access lost native methods: %#v", items)
		}
	})
}

// TestCompletionStructWithTraitImpl guards trait-impl methods on structs.
func TestCompletionStructWithTraitImpl(t *testing.T) {
	dir := t.TempDir()
	source := `trait Render {
  fn describe() Str
}

struct Board {
  cells: [Str],
}

impl Render for Board {
  fn describe() Str {
    "board"
  }
}

fn main(board: Board) {
  board.
}
`
	path := filepath.Join(dir, "test.ard")
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)
	items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 15, Character: 8})

	var haveDescribe bool
	for _, item := range items {
		if item.Label == "describe" {
			haveDescribe = true
		}
	}
	if !haveDescribe {
		t.Fatalf("trait-impl method 'describe' missing: %#v", items)
	}
}

// TestRenameFromSpansCrossFile verifies nominal renames edit every file that
// references the entity.
func TestRenameFromSpansCrossFile(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	mathSource := "fn inc(value: Int) Int {\n  value + 1\n}\n"
	mathPath := filepath.Join(root, "math.ard")
	os.WriteFile(mathPath, []byte(mathSource), 0o644)
	mainSource := "use proj/math\n\nfn main() Int {\n  math::inc(1)\n}\n"
	mainPath := filepath.Join(root, "main.ard")
	os.WriteFile(mainPath, []byte(mainSource), 0o644)

	srv := NewServer()
	docURI := uri.File(mainPath)
	srv.cache.Open(docURI, "ard", 1, mainSource)

	edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 3, Character: 9}, "bump")
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil {
		t.Fatal("expected cross-file rename edit")
	}
	mathEdits := edit.Changes[uri.File(mathPath)]
	mainEdits := edit.Changes[uri.File(mainPath)]
	if len(mathEdits) != 1 {
		t.Fatalf("expected 1 edit in math.ard (the declaration), got %#v", edit.Changes)
	}
	if len(mainEdits) != 1 {
		t.Fatalf("expected 1 edit in main.ard (the call), got %#v", edit.Changes)
	}
	if mathEdits[0].NewText != "bump" || mainEdits[0].NewText != "bump" {
		t.Fatal("wrong replacement text")
	}
	// The declaration edit must cover exactly the identifier.
	if mathEdits[0].Range.Start.Character != 3 || mathEdits[0].Range.End.Character != 6 {
		t.Fatalf("declaration edit range imprecise: %#v", mathEdits[0].Range)
	}
}

// TestRangeHoldsIdentifierGuard exercises the rename verification guard
// directly: only ranges holding exactly the identifier verify, so any
// unverifiable range aborts the whole rename (no partial edits).
func TestRangeHoldsIdentifierGuard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.ard")
	source := "fn helper() Int {\n  1\n}\n"
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	mk := func(line, start, end uint32) protocol.Location {
		return protocol.Location{
			URI: protocol.DocumentURI(docURI),
			Range: protocol.Range{
				Start: protocol.Position{Line: line, Character: start},
				End:   protocol.Position{Line: line, Character: end},
			},
		}
	}
	if !srv.rangeHoldsIdentifier(mk(0, 3, 9), "helper") {
		t.Fatal("exact identifier range failed verification")
	}
	if srv.rangeHoldsIdentifier(mk(0, 0, 9), "helper") {
		t.Fatal("range including the fn keyword must not verify")
	}
	if srv.rangeHoldsIdentifier(mk(0, 3, 8), "helper") {
		t.Fatal("truncated range must not verify")
	}
	if srv.rangeHoldsIdentifier(protocol.Location{
		URI: protocol.DocumentURI(docURI),
		Range: protocol.Range{
			Start: protocol.Position{Line: 0, Character: 3},
			End:   protocol.Position{Line: 2, Character: 1},
		},
	}, "helper") {
		t.Fatal("multi-line range must not verify")
	}
}

// TestSignatureHelpFromSpans covers the span-based signature path: function,
// method, and builtin calls with active-parameter tracking.
func TestSignatureHelpFromSpans(t *testing.T) {
	dir := t.TempDir()
	source := `struct Board {
  cells: [Str],
}
impl Board {
  fn play(player: Str, pos: Int) Bool {
    true
  }
}

fn configure(width: Int, height: Int, title: Str) {}

fn main(board: Board) {
  configure(80, 24, "demo")
  board.play("x", 0)
}
`
	path := filepath.Join(dir, "test.ard")
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	t.Run("function second arg", func(t *testing.T) {
		help := srv.signatureHelpFromSpans(context.Background(), docURI, source, protocol.Position{Line: 12, Character: 17})
		if help == nil || len(help.Signatures) == 0 {
			t.Fatal("no signature help")
		}
		if want := "fn configure(width: Int, height: Int, title: Str) Void"; help.Signatures[0].Label != want {
			t.Fatalf("label = %q, want %q", help.Signatures[0].Label, want)
		}
		if help.ActiveParameter != 1 {
			t.Fatalf("active parameter = %d, want 1", help.ActiveParameter)
		}
	})
	t.Run("method first arg", func(t *testing.T) {
		help := srv.signatureHelpFromSpans(context.Background(), docURI, source, protocol.Position{Line: 13, Character: 14})
		if help == nil || len(help.Signatures) == 0 {
			t.Fatal("no signature help")
		}
		if want := "fn Board.play(player: Str, pos: Int) Bool"; help.Signatures[0].Label != want {
			t.Fatalf("label = %q, want %q", help.Signatures[0].Label, want)
		}
		if help.ActiveParameter != 0 {
			t.Fatalf("active parameter = %d, want 0", help.ActiveParameter)
		}
	})
}

// TestStaticCompletionFromSpans covers module members, enum variants, and
// Type::fn statics on the span path.
func TestStaticCompletionFromSpans(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	os.WriteFile(filepath.Join(root, "math.ard"), []byte("fn inc(v: Int) Int {\n  v + 1\n}\n\nfn dec(v: Int) Int {\n  v - 1\n}\n"), 0o644)
	source := `use proj/math

enum Color {
  Red,
  Green,
}

struct Board {
  cells: [Str],
}

fn Board::empty() Board {
  Board{cells: []}
}

fn main() {
  math::
}
`
	path := filepath.Join(root, "main.ard")
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	labels := func(items []protocol.CompletionItem) map[string]bool {
		out := map[string]bool{}
		for _, item := range items {
			out[item.Label] = true
		}
		return out
	}

	t.Run("module members", func(t *testing.T) {
		items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 16, Character: 8})
		got := labels(items)
		if !got["inc"] || !got["dec"] {
			t.Fatalf("module members missing: %#v", items)
		}
	})
	t.Run("enum variants", func(t *testing.T) {
		src := strings.Replace(source, "math::", "Color::", 1)
		srv.cache.Update(docURI, 2, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 16, Character: 9})
		got := labels(items)
		if !got["Red"] || !got["Green"] {
			t.Fatalf("enum variants missing: %#v", items)
		}
	})
	t.Run("type statics", func(t *testing.T) {
		src := strings.Replace(source, "math::", "Board::", 1)
		srv.cache.Update(docURI, 3, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 16, Character: 9})
		got := labels(items)
		if !got["empty"] {
			t.Fatalf("static function missing: %#v", items)
		}
	})
}

func TestCompletionUnqualifiedEnumMatchPatterns(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	source := strings.Join([]string{
		"enum Color {",
		"  Red,",
		"  Green,",
		"}",
		"",
		"fn main() {",
		"  let color = Color::Red",
		"  match color {",
		"    Red => \"red\",",
		"    ",
		"  }",
		"}",
		"",
	}, "\n")
	path := filepath.Join(root, "main.ard")
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	assertVariants := func(t *testing.T, items []protocol.CompletionItem) {
		t.Helper()
		for _, label := range []string{"Red", "Green"} {
			item, ok := completionItemByLabel(items, label)
			if !ok {
				t.Fatalf("enum variant %q missing from %#v", label, items)
			}
			if item.Kind != protocol.CompletionItemKindEnumMember || item.Detail != "Color" {
				t.Fatalf("enum variant %q = %#v", label, item)
			}
		}
	}

	t.Run("empty pattern", func(t *testing.T) {
		items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 9, Character: 4})
		assertVariants(t, items)
		item, _ := completionItemByLabel(items, "Green")
		want := protocol.Range{Start: protocol.Position{Line: 9, Character: 4}, End: protocol.Position{Line: 9, Character: 4}}
		if item.TextEdit == nil || item.TextEdit.Range != want || item.TextEdit.NewText != "Green" {
			t.Fatalf("empty-pattern text edit = %#v, want range %#v with Green", item.TextEdit, want)
		}
	})

	t.Run("partial pattern", func(t *testing.T) {
		partial := strings.Replace(source, "    \n", "    Gr\n", 1)
		srv.cache.Update(docURI, 2, partial)
		items := srv.completionFromSpans(context.Background(), docURI, partial, protocol.Position{Line: 9, Character: 6})
		assertVariants(t, items)
		item, _ := completionItemByLabel(items, "Green")
		want := protocol.Range{Start: protocol.Position{Line: 9, Character: 4}, End: protocol.Position{Line: 9, Character: 6}}
		if item.TextEdit == nil || item.TextEdit.Range != want || item.TextEdit.NewText != "Green" {
			t.Fatalf("partial-pattern text edit = %#v, want range %#v with Green", item.TextEdit, want)
		}
	})

	t.Run("partial pattern before existing arm", func(t *testing.T) {
		partial := strings.Replace(source, "    \n", "    Gr => \"green\"\n", 1)
		srv.cache.Update(docURI, 3, partial)
		items := srv.completionFromSpans(context.Background(), docURI, partial, protocol.Position{Line: 9, Character: 6})
		assertVariants(t, items)
	})

	t.Run("not in arm body", func(t *testing.T) {
		body := strings.Replace(source, "    Red => \"red\",\n    \n", "    Red => {\n      Gr\n    },\n    _ => {}\n", 1)
		srv.cache.Update(docURI, 4, body)
		items := srv.completionFromSpans(context.Background(), docURI, body, protocol.Position{Line: 9, Character: 8})
		if len(items) != 0 {
			t.Fatalf("arm body completions = %#v, want none", items)
		}
	})
}

// TestStaticCompletionAliasedImport covers `use x as y` alias resolution.
func TestStaticCompletionAliasedImport(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	os.WriteFile(filepath.Join(root, "math.ard"), []byte("fn inc(v: Int) Int {\n  v + 1\n}\n"), 0o644)
	source := "use proj/math as m\n\nfn main() {\n  m::\n}\n"
	path := filepath.Join(root, "main.ard")
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 3, Character: 5})
	found := false
	for _, item := range items {
		if item.Label == "inc" {
			found = true
		}
	}
	if !found {
		t.Fatalf("aliased module member missing: %#v", items)
	}
}

// TestStaticCompletionPreludeAndImportedTypes covers Result:: prelude
// statics and imported enum variants / Type::fn statics.
func TestStaticCompletionPreludeAndImportedTypes(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"proj\"\nard = \">= 0.1.0\"\n"), 0o644)
	os.WriteFile(filepath.Join(root, "shapes.ard"), []byte(`enum Color {
  Red,
  Green,
}

struct Board {
  cells: [Str],
}

fn Board::empty() Board {
  Board{cells: []}
}
`), 0o644)
	source := "use proj/shapes\n\nfn main() {\n  Result::\n}\n"
	path := filepath.Join(root, "main.ard")
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	labels := func(items []protocol.CompletionItem) map[string]bool {
		out := map[string]bool{}
		for _, item := range items {
			out[item.Label] = true
		}
		return out
	}

	t.Run("prelude Result statics", func(t *testing.T) {
		items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 3, Character: 10})
		got := labels(items)
		if !got["ok"] || !got["err"] {
			t.Fatalf("Result:: statics missing: %#v", items)
		}
	})
	t.Run("imported enum variants", func(t *testing.T) {
		src := strings.Replace(source, "Result::", "Color::", 1)
		srv.cache.Update(docURI, 2, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 3, Character: 9})
		got := labels(items)
		if !got["Red"] || !got["Green"] {
			t.Fatalf("imported enum variants missing: %#v", items)
		}
	})
	t.Run("imported type statics", func(t *testing.T) {
		src := strings.Replace(source, "Result::", "Board::", 1)
		srv.cache.Update(docURI, 3, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 3, Character: 9})
		got := labels(items)
		if !got["empty"] {
			t.Fatalf("imported type statics missing: %#v", items)
		}
	})
}

// TestNonASCIIColumns verifies UTF-16/byte column conversion end to end:
// hover, references, and rename on an identifier that sits after a
// multi-byte string literal on the same line.
func TestNonASCIIColumns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.ard")
	// "héllo wörld" contains two 2-byte runes: byte columns and UTF-16
	// columns diverge for everything after the literal.
	source := "fn main() {\n  let greeting = \"héllo wörld\"\n  let count = 1\n  let x = greeting\n  let y = count\n}\n"
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	// Hover on `greeting` use (line 3, UTF-16 col 10).
	info := srv.hoverFromSpans(context.Background(), docURI, protocol.Position{Line: 3, Character: 11})
	if info == nil || !strings.Contains(info.content, "Str") {
		t.Fatalf("hover over non-ASCII-adjacent identifier failed: %#v", info)
	}

	// References on `greeting`: the declaration line contains multi-byte
	// runes, so the returned columns must be UTF-16.
	refs, err := srv.referencesFromSpans(context.Background(), docURI, protocol.Position{Line: 3, Character: 11}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("expected decl + use, got %#v", refs)
	}

	// Rename must verify and produce edits despite the multi-byte line.
	edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 3, Character: 11}, "message")
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil || len(edit.Changes[docURI]) != 2 {
		t.Fatalf("rename across non-ASCII line failed: %#v", edit)
	}
}

// TestSurrogatePairColumns covers the 2-unit UTF-16 path (astral runes):
// emoji occupy 4 bytes and 2 UTF-16 units, so both conversions diverge.
func TestSurrogatePairColumns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.ard")
	source := "fn main() {\n  let tag = \"🎉🎉\"\n  let x = tag\n}\n"
	os.WriteFile(path, []byte(source), 0o644)
	srv := NewServer()
	docURI := uri.File(path)
	srv.cache.Open(docURI, "ard", 1, source)

	refs, err := srv.referencesFromSpans(context.Background(), docURI, protocol.Position{Line: 2, Character: 11}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("expected decl + use over emoji line, got %#v", refs)
	}
	edit, err := srv.renameFromSpans(context.Background(), docURI, protocol.Position{Line: 2, Character: 11}, "label")
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil || len(edit.Changes[docURI]) != 2 {
		t.Fatalf("rename over emoji line failed: %#v", edit)
	}
	// The declaration line contains emoji after the identifier; its edit
	// must still target `tag` exactly (UTF-16 col 6..9).
	for _, e := range edit.Changes[docURI] {
		if e.Range.Start.Line == 1 && (e.Range.Start.Character != 6 || e.Range.End.Character != 9) {
			t.Fatalf("declaration edit range wrong on emoji line: %#v", e.Range)
		}
	}
}

// TestCompletionBuiltinReceivers guards dot-completion on builtin types —
// the most common completion class (was silently lost once during cutover).
func TestCompletionForeignScalarPrimitiveFallback(t *testing.T) {
	source := `use go:time

fn main() {
  let duration: time::Duration = time::Second
  duration.
}
`
	srv, docURI := spanServer(t, source, "")
	items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 4, Character: 11})
	for _, item := range items {
		if item.Label == "to_str" && strings.Contains(item.Detail, "Str") {
			return
		}
	}
	t.Fatalf("time.Duration primitive fallback completion missing: %#v", items)
}

func TestCompletionBuiltinReceivers(t *testing.T) {
	source := `fn main() {
  let s = "hello"
  let items = [1, 2]
  let m: [Str: Int] = ["a": 1]
  let maybe = items.at(0)
  s.
}
`
	srv, docURI := spanServer(t, source, "")
	labels := func(items []protocol.CompletionItem) map[string]string {
		out := map[string]string{}
		for _, item := range items {
			out[item.Label] = item.Detail
		}
		return out
	}

	t.Run("str", func(t *testing.T) {
		items := srv.completionFromSpans(context.Background(), docURI, source, protocol.Position{Line: 5, Character: 4})
		got := labels(items)
		if _, ok := got["is_empty"]; !ok {
			t.Fatalf("Str builtin methods missing: %#v", items)
		}
		if _, ok := got["trim"]; !ok {
			t.Fatalf("Str trim missing: %#v", items)
		}
	})
	t.Run("list", func(t *testing.T) {
		src := strings.Replace(source, "  s.\n", "  items.\n", 1)
		srv.cache.Update(docURI, 2, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 5, Character: 8})
		got := labels(items)
		if _, ok := got["push"]; !ok {
			t.Fatalf("List push missing: %#v", items)
		}
		if detail, ok := got["at"]; !ok || !strings.Contains(detail, "Int?") {
			t.Fatalf("List at should return Int? on [Int], got %q", detail)
		}
	})
	t.Run("map", func(t *testing.T) {
		src := strings.Replace(source, "  s.\n", "  m.\n", 1)
		srv.cache.Update(docURI, 3, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 5, Character: 4})
		if _, ok := labels(items)["keys"]; !ok {
			t.Fatalf("Map keys missing: %#v", items)
		}
	})
	t.Run("maybe", func(t *testing.T) {
		src := strings.Replace(source, "  s.\n", "  maybe.\n", 1)
		srv.cache.Update(docURI, 4, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 5, Character: 8})
		got := labels(items)
		if detail, ok := got["or"]; !ok || !strings.Contains(detail, "Int") {
			t.Fatalf("Maybe or missing or unspecialized: %#v", items)
		}
	})
	t.Run("sized scalar", func(t *testing.T) {
		src := strings.Replace(source, "  s.\n", "  let value: Int64 = 1\n  value.\n", 1)
		srv.cache.Update(docURI, 5, src)
		items := srv.completionFromSpans(context.Background(), docURI, src, protocol.Position{Line: 6, Character: 8})
		if detail, ok := labels(items)["to_str"]; !ok || !strings.Contains(detail, "Str") {
			t.Fatalf("Int64 to_str missing or has wrong signature: %#v", items)
		}
	})
}

func TestPrivateModuleVariableNavigation(t *testing.T) {
	for _, tt := range []struct{ name, decl string }{
		{"well typed", `private let private = 1`},
		{"invalid initializer", `private let private: Int = "wrong"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkPrivateModuleVariableNavigation(t, tt.decl+"\nlet visible = private\n")
		})
	}
}

func checkPrivateModuleVariableNavigation(t *testing.T, source string) {
	t.Helper()
	srv, docURI := spanServer(t, source, "")
	ctx := context.Background()
	decl := protocol.Position{Line: 0, Character: 12}
	use := protocol.Position{Line: 1, Character: 14}
	defs := srv.definitionFromSpans(ctx, docURI, use)
	if len(defs) != 1 || defs[0].URI != protocol.DocumentURI(docURI) || defs[0].Range.Start != decl {
		t.Errorf("definition = %#v, want variable name at %v", defs, decl)
	}
	for _, from := range []protocol.Position{decl, use} {
		refs, err := srv.referencesFromSpans(ctx, docURI, from, true)
		if err != nil || len(refs) != 2 || refs[0].Range.Start != decl || refs[1].Range.Start != use {
			t.Errorf("references from %v = %#v, %v; want variable name and local use", from, refs, err)
		}
		edit, err := srv.renameFromSpans(ctx, docURI, from, "label")
		if err != nil || edit == nil {
			t.Fatalf("rename from %v = %#v, %v", from, edit, err)
		}
		edits := edit.Changes[docURI]
		if len(edit.Changes) != 1 || len(edits) != 2 {
			t.Fatalf("rename from %v: want two same-file edits, got %#v", from, edit)
		}
		for _, e := range edits {
			start, end := e.Range.Start, e.Range.End
			if (start != decl && start != use) || end.Line != start.Line || end.Character != start.Character+7 || e.NewText != "label" {
				t.Errorf("rename from %v produced unexpected edit %#v", from, e)
			}
		}
	}
}
