package interp_test

import (
	"context"
	"errors"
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
