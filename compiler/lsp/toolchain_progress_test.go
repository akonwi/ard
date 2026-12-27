package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

// clientMessage is one message the editor side of a test connection received.
type clientMessage struct {
	method string
	params json.RawMessage
}

// progressClient connects a server-side jsonrpc2 connection to a fake editor
// that records what it receives. Requests are answered once release is closed.
func progressClient(t *testing.T) (jsonrpc2.Conn, <-chan clientMessage, chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	serverPipe, clientPipe := net.Pipe()
	t.Cleanup(func() {
		cancel()
		serverPipe.Close()
		clientPipe.Close()
	})
	serverConn := jsonrpc2.NewConn(jsonrpc2.NewStream(serverPipe))
	serverConn.Go(ctx, jsonrpc2.MethodNotFoundHandler)

	received := make(chan clientMessage, 16)
	release := make(chan struct{})
	clientConn := jsonrpc2.NewConn(jsonrpc2.NewStream(clientPipe))
	clientConn.Go(ctx, func(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
		received <- clientMessage{method: req.Method(), params: req.Params()}
		if _, isCall := req.(*jsonrpc2.Call); isCall {
			go func() {
				select {
				case <-release:
				case <-ctx.Done():
				}
				_ = reply(ctx, nil, nil)
			}()
		}
		return nil
	})
	return serverConn, received, release
}

func nextMessage(t *testing.T, received <-chan clientMessage) clientMessage {
	t.Helper()
	select {
	case msg := <-received:
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("the editor received nothing")
		return clientMessage{}
	}
}

func TestToolchainProgressReportsWorkDoneProgress(t *testing.T) {
	conn, received, release := progressClient(t)
	close(release)
	progress := newToolchainProgress(conn, true)

	progress.Begin("Downloading Go 1.27.5 for darwin/arm64")
	create := nextMessage(t, received)
	if create.method != protocol.MethodWorkDoneProgressCreate {
		t.Fatalf("first message = %s, want %s", create.method, protocol.MethodWorkDoneProgressCreate)
	}
	var created struct {
		Token json.RawMessage `json:"token"`
	}
	if err := json.Unmarshal(create.params, &created); err != nil {
		t.Fatal(err)
	}

	begin := nextMessage(t, received)
	var beginParams struct {
		Token json.RawMessage `json:"token"`
		Value struct {
			Kind  string `json:"kind"`
			Title string `json:"title"`
		} `json:"value"`
	}
	if err := json.Unmarshal(begin.params, &beginParams); err != nil {
		t.Fatal(err)
	}
	if begin.method != protocol.MethodProgress || beginParams.Value.Kind != "begin" || beginParams.Value.Title != "Downloading Go 1.27.5 for darwin/arm64" {
		t.Fatalf("second message = %s %s, want a begin with the title", begin.method, begin.params)
	}
	if string(beginParams.Token) != string(created.Token) {
		t.Fatalf("begin token %s, want the created token %s", beginParams.Token, created.Token)
	}

	progress.End(nil)
	end := nextMessage(t, received)
	var endParams struct {
		Token json.RawMessage `json:"token"`
		Value struct {
			Kind string `json:"kind"`
		} `json:"value"`
	}
	if err := json.Unmarshal(end.params, &endParams); err != nil {
		t.Fatal(err)
	}
	if end.method != protocol.MethodProgress || endParams.Value.Kind != "end" || string(endParams.Token) != string(created.Token) {
		t.Fatalf("third message = %s %s, want an end for the created token", end.method, end.params)
	}
}

// Begin and End run on the goroutine that resolves the toolchain, which can
// hold analysis locks that the JSON-RPC reader needs. They must return without
// waiting for the editor to answer window/workDoneProgress/create.
func TestToolchainProgressDoesNotWaitForTheEditor(t *testing.T) {
	conn, received, release := progressClient(t)
	progress := newToolchainProgress(conn, true)

	returned := make(chan struct{})
	go func() {
		progress.Begin("Downloading Go")
		progress.End(nil)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("Begin or End waited for the editor's answer")
	}

	if msg := nextMessage(t, received); msg.method != protocol.MethodWorkDoneProgressCreate {
		t.Fatalf("first message = %s, want %s", msg.method, protocol.MethodWorkDoneProgressCreate)
	}
	close(release)
	if msg := nextMessage(t, received); !strings.Contains(string(msg.params), `"begin"`) {
		t.Fatalf("second message = %s %s, want the begin", msg.method, msg.params)
	}
	if msg := nextMessage(t, received); !strings.Contains(string(msg.params), `"end"`) {
		t.Fatalf("third message = %s %s, want the end", msg.method, msg.params)
	}
}

func TestToolchainProgressLogsWithoutWorkDoneSupport(t *testing.T) {
	conn, received, release := progressClient(t)
	close(release)
	progress := newToolchainProgress(conn, false)

	progress.Begin("Downloading Go 1.27.5 for darwin/arm64")
	progress.End(errors.New("proxy unreachable"))

	for _, want := range []string{"Downloading Go 1.27.5 for darwin/arm64", "proxy unreachable"} {
		msg := nextMessage(t, received)
		if msg.method != protocol.MethodWindowLogMessage || !strings.Contains(string(msg.params), want) {
			t.Fatalf("message = %s %s, want a log message containing %q", msg.method, msg.params, want)
		}
	}
}
