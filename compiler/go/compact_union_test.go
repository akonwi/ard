package gotarget

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompactUnionLayoutSizesAndNoScan(t *testing.T) {
	program := lowerSource(t, `
		struct Box { x: Float64, y: Float64, w: Float64, h: Float64, r: Float64, g: Float64, b: Float64, a: Float64, bw: Float64, br: Float64, color: Str?, filled: Bool }
		struct Text { content: Str, x: Float64, y: Float64, size: Float64, weight: Int, italic: Bool, color_r: Float64, color_g: Float64, color_b: Float64, color_a: Float64, font: Str?, align: Int, wrap: Bool }
		struct Line { x1: Float64, y1: Float64, x2: Float64, y2: Float64, width: Float64, r: Float64, g: Float64, b: Float64, a: Float64 }
		struct Image { path: Str, x: Float64, y: Float64, w: Float64, h: Float64, opacity: Float64, clip: Bool }
		struct PushClip { x: Float64, y: Float64, w: Float64, h: Float64 }
		struct PopClip {}
		struct PushOpacity { opacity: Float64 }
		struct PopOpacity {}
		struct Backdrop { x: Float64, y: Float64, w: Float64, h: Float64, blur: Float64, alpha: Float64 }
		struct Pane { id: Int, x: Float64, y: Float64, w: Float64, h: Float64, title: Str, flags: Int, active: Bool }

		type Item = Box | Text | Line | Image | PushClip | PopClip | PushOpacity | PopOpacity | Backdrop | Pane
		type Value = Int | Str
		type Tiny = Bool | Byte
		type Floats = PushClip | Backdrop

		fn main() {}
	`)

	workspace, err := GenerateSources(program, Options{})
	if err != nil {
		t.Fatalf("GenerateSources failed: %v", err)
	}
	var src string
	for path, content := range workspace {
		if strings.HasSuffix(path, ".go") {
			src += string(content)
		}
	}

	// Item must use compact slot banks, not 10 separate struct fields.
	if !strings.Contains(src, "type Item struct{ ArdTag uint32; ArdScalars [") {
		t.Fatalf("expected compact Item struct, got:\n%s", src)
	}
	if strings.Contains(src, "Box Box; Text Text;") {
		t.Fatalf("Item still holds all member structs side by side:\n%s", src)
	}
	// Value (Int | Str) shrinks from 32B to 24B.
	if !strings.Contains(src, "type Value struct{ ArdTag uint32; ArdScalars [1]uint64; ArdPtrs [1]unsafe.Pointer }") {
		t.Fatalf("expected compact Value struct, got:\n%s", src)
	}
	// Tiny (Bool | Byte) must stay legacy 8B rather than growing to 16B.
	if strings.Contains(src, "type Tiny struct{ ArdTag uint32; ArdScalars") {
		t.Fatalf("Tiny (Bool | Byte) should stay legacy struct:\n%s", src)
	}
	// Pure-float union has NO ArdPtrs field (GC marks slice NOSCAN).
	if !strings.Contains(src, "type Floats struct{ ArdTag uint32; ArdScalars [6]uint64 }") {
		t.Fatalf("expected NOSCAN compact Floats struct with no ArdPtrs, got:\n%s", src)
	}
}

func TestCompactUnionRoundTripEveryMemberKind(t *testing.T) {
	program := lowerSource(t, `
		use go:encoding/json
		use go:time

		enum Kind { a = 1, b = 7 }
		struct Empty {}
		struct Box {
			label: Str,
			nums: [Int],
			opt: Int?,
			flag: Bool,
			ratio: Float64,
			b: Byte,
			r: Rune,
			k: Kind,
			res: Int!Str,
			when: time::Time,
			meta: [Str: Int],
			fun: fn(Int) Int,
		}
		struct Other {
			x: Float64,
			y: Float64,
			tags: [Str],
			extra: [Str: Int],
			when: time::Time,
		}

		type Nested = Int | Str
		struct Wrap {
			inner: Nested,
			pair: (Int, Str),
		}
		type Big = Empty | Box | Other | Wrap | Void

		fn main() {
			// Zero-value list elements with maps/funcs/slices/strings must not panic when unpacked.
			let zeros = List::new<Big>(size: 2)
			match zeros.at(0).expect("zero 0") {
				Empty(_) => {},
				_ => panic("expected zero Empty"),
			}

			mut nums = List::new<Int>(cap: 8)
			(&mut nums).push(10)
			(&mut nums).push(20)
			let t = time::Unix(1700000000, 0)
			mut meta: [Str: Int] = ["k": 9]
			let f = fn(n: Int) Int { n + 5 }

			let items: [Big] = [
				Empty{},
				Box{
					label: "héllo",
					nums: nums,
					opt: Maybe::new(99),
					flag: true,
					ratio: 3.5,
					b: Byte::from(250),
					r: 'λ',
					k: Kind::b,
					res: Result::ok(77),
					when: t,
					meta: meta,
					fun: f,
				},
				Box{
					label: "",
					nums: List::new<Int>(),
					opt: Maybe::new<Int>(),
					flag: false,
					ratio: -0.25,
					b: Byte::from(0),
					r: 'A',
					k: Kind::a,
					res: Result::err("boom"),
					when: t,
					meta: [:],
					fun: fn(n: Int) Int { n },
				},
				Other{x: 1.25, y: 2.75, tags: ["a", "b"], extra: ["z": 3], when: t},
				Wrap{inner: "nested", pair: (11, "pair")},
				(),
			]

			match items.at(1).expect("item 1") {
				Box(bx) => {
					if bx.label != "héllo" { panic("label mismatch: {bx.label}") }
					if bx.nums.size() != 2 or bx.nums.at(1).or(0) != 20 { panic("nums mismatch") }
					if bx.nums.size() != 2 { panic("nums size mismatch") }
					if bx.opt.or(0) != 99 { panic("opt mismatch") }
					if not bx.flag { panic("flag mismatch") }
					if bx.ratio != 3.5 { panic("ratio mismatch") }
					if bx.b != Byte::from(250) { panic("byte mismatch") }
					if bx.r != 'λ' { panic("rune mismatch") }
					if bx.k != Kind::b { panic("enum mismatch") }
					if bx.res.or(0) != 77 { panic("res mismatch") }
					if bx.when.Unix() != 1700000000 { panic("time mismatch") }
					if bx.meta.get("k").or(0) != 9 { panic("map mismatch") }
					let fn_val = bx.fun
					if fn_val(10) != 15 { panic("fn mismatch") }
				},
				_ => panic("expected Box"),
			}

			match items.at(2).expect("item 2") {
				Box(bx) => {
					if bx.label != "" { panic("empty label mismatch") }
					if bx.nums.size() != 0 { panic("empty nums mismatch") }
					if bx.opt.is_some() { panic("none opt mismatch") }
					if bx.flag { panic("false flag mismatch") }
					if bx.ratio != -0.25 { panic("neg float mismatch") }
					match bx.res {
						err(msg) => {
							if msg != "boom" { panic("err msg mismatch") }
						},
						_ => panic("expected err"),
					}
				},
				_ => panic("expected Box 2"),
			}

			match items.at(4).expect("item 4") {
				Wrap(w) => {
					match w.inner {
						Str(s) => {
							if s != "nested" { panic("nested union mismatch") }
						},
						_ => panic("expected nested Str"),
					}
					let p0, p1 = w.pair
					if p0 != 11 or p1 != "pair" { panic("tuple mismatch") }
				},
				_ => panic("expected Wrap"),
			}

			// Verify JSON marshaling still unwraps the active member.
			let n: Nested = 42
			let j = try json::Marshal(n) -> err { panic(err) }
			if Str::from(j) != "42" {
				panic("json mismatch: {Str::from(j)}")
			}
		}
	`)

	dir := t.TempDir()
	files, err := GenerateSources(program, Options{})
	if err != nil {
		t.Fatalf("GenerateSources failed: %v", err)
	}
	if err := writeGeneratedRuntimePackage(&workspaceWriter{root: dir}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module generated\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Run under -race and -d=checkptr to verify GC/unsafe soundness!
	cmd := exec.Command("go", "run", "-race", "-gcflags=all=-d=checkptr", ".")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("compact union runtime test failed: %v\nstdout: %s\nstderr: %s", err, out, stderr.String())
	}
}

func TestCompactUnionMemberNamedArdTag(t *testing.T) {
	program := lowerSource(t, `
		struct ArdTag { n: Int }
		struct Other { a: Float64, b: Float64, c: Float64 }
		type U = ArdTag | Other

		fn main() {
			let u: U = ArdTag{n: 55}
			match u {
				ArdTag(v) => {
					if v.n != 55 { panic("wrong n") }
				},
				Other(_) => panic("wrong tag"),
			}
		}
	`)
	if err := RunProgram(program, []string{"ard", "run", "ardtag.ard"}); err != nil {
		t.Fatalf("RunProgram failed: %v", err)
	}
}
