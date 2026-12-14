package gotarget

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
)

func TestRunProgramInstantiatesNamedGenericGoFuncTypesWithArdStructs(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"namedgenericfunc\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "go.mod"), []byte("module namedgenericfunc\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(projectDir, "ffi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ffi", "ffi.go"), []byte(`package ffi

import "context"

type HandlerFor[In any] func(input In) error

func (h HandlerFor[In]) Invoke(input In) error {
	return h(input)
}

func Register[In any](input In, h HandlerFor[In]) error {
	return h(input)
}

func Wrap[In any](h HandlerFor[In]) HandlerFor[In] {
	return h
}

type Server struct {
	LastName string
}

type Tool struct {
	Name string
}

type CallToolRequest struct {
	RequestID string
}

type CallToolResult struct {
	Summary string
}

type ToolHandlerFor[In, Out any] func(context.Context, *CallToolRequest, In) (*CallToolResult, Out, error)

func AddTool[In, Out any](s *Server, t *Tool, input In, h ToolHandlerFor[In, Out]) (*CallToolResult, Out, error) {
	s.LastName = t.Name
	return h(context.Background(), &CallToolRequest{RequestID: "req-1"}, input)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	if err := os.WriteFile(mainPath, []byte(`use go:context
use go:namedgenericfunc/ffi

struct PingInput {
  message: Str,
}

struct PingOutput {
  reply: Str,
}

fn main() {
  mut seen = ""
  let res = ffi::Register<PingInput>(PingInput{message: "hi"}, fn(input: PingInput) Void!Error {
    seen = input.message
    Result::ok(())
  })
  if res.is_err() { panic("register failed") }
  if not (seen == "hi") { panic("handler did not receive input") }

  let wrapped = ffi::Wrap<PingInput>(fn(input: PingInput) Void!Error {
    seen = input.message + "!"
    Result::ok(())
  })
  if wrapped.Invoke(PingInput{message: "method"}).is_err() { panic("method invoke failed") }
  if not (seen == "method!") { panic("method invoke saw wrong input") }
  if wrapped(PingInput{message: "direct"}).is_err() { panic("direct call failed") }
  if not (seen == "direct!") { panic("direct call saw wrong input") }

  let server = &mut ffi::Server{}
  let tool = &mut ffi::Tool{Name: "ping"}
  let call_result = ffi::AddTool<PingInput, PingOutput>(
    server,
    tool,
    PingInput{message: "hello"},
    fn(ctx: context::Context, req: &mut ffi::CallToolRequest, input: PingInput) (&mut ffi::CallToolResult, PingOutput)!Error {
      let _ = ctx
      Result::ok((&mut ffi::CallToolResult{Summary: req.RequestID}, PingOutput{reply: "pong:" + input.message}))
    },
  )
  let tool_res, out = call_result.expect("AddTool failed")
  if not (server.LastName == "ping") { panic("server did not record tool name") }
  if not (tool_res.Summary == "req-1") { panic("wrong request id") }
  if not (out.reply == "pong:hello") { panic("wrong output") }

  // Same AddTool call with In and Out inferred from the closure alone.
  let inferred_res = ffi::AddTool(
    server,
    tool,
    PingInput{message: "inferred"},
    fn(ctx: context::Context, req: &mut ffi::CallToolRequest, input: PingInput) (&mut ffi::CallToolResult, PingOutput)!Error {
      let _ = ctx
      Result::ok((&mut ffi::CallToolResult{Summary: req.RequestID}, PingOutput{reply: "pong:" + input.message}))
    },
  )
  let inferred_tool_res, inferred_out = inferred_res.expect("inferred AddTool failed")
  if not (inferred_tool_res.Summary == "req-1") { panic("wrong inferred request id") }
  if not (inferred_out.reply == "pong:inferred") { panic("wrong inferred output") }

  // Inference when only the closure mentions In and Out.
  let wrapped_inferred = ffi::Wrap(fn(input: PingInput) Void!Error {
    seen = input.message + "?"
    Result::ok(())
  })
  if wrapped_inferred(PingInput{message: "auto"}).is_err() { panic("inferred wrap call failed") }
  if not (seen == "auto?") { panic("inferred wrap saw wrong input") }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := frontend.LoadModule(mainPath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	if err := RunProgram(program, []string{"ard", "run", mainPath}, loaded.ProjectInfo); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
