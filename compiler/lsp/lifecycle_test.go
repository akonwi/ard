package lsp

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

// startServer runs a server over one end of a pipe and returns a client
// connection on the other, and a channel that receives what serve returned.
func startServer(t *testing.T) (jsonrpc2.Conn, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	serverPipe, clientPipe := net.Pipe()
	t.Cleanup(func() {
		cancel()
		clientPipe.Close()
		serverPipe.Close()
	})

	done := make(chan error, 1)
	go func() { done <- NewServer().serve(ctx, serverPipe) }()

	client := jsonrpc2.NewConn(jsonrpc2.NewStream(clientPipe))
	client.Go(ctx, func(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
		return reply(ctx, nil, nil)
	})
	var result protocol.InitializeResult
	if _, err := client.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		RootURI: protocol.DocumentURI(uri.File(t.TempDir())),
	}, &result); err != nil {
		t.Fatal(err)
	}
	if err := client.Notify(ctx, protocol.MethodInitialized, protocol.InitializedParams{}); err != nil {
		t.Fatal(err)
	}
	return client, done
}

func waitForServer(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("the server kept running")
		return nil
	}
}

func TestExitAfterShutdownStopsTheServer(t *testing.T) {
	client, done := startServer(t)
	ctx := context.Background()
	if _, err := client.Call(ctx, protocol.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Notify(ctx, protocol.MethodExit, nil); err != nil {
		t.Fatal(err)
	}
	if err := waitForServer(t, done); err != nil {
		t.Fatalf("serve = %v, want nil after shutdown and exit", err)
	}
}

func TestExitWithoutShutdownStopsTheServerWithAnError(t *testing.T) {
	client, done := startServer(t)
	if err := client.Notify(context.Background(), protocol.MethodExit, nil); err != nil {
		t.Fatal(err)
	}
	if err := waitForServer(t, done); !errors.Is(err, errExitWithoutShutdown) {
		t.Fatalf("serve = %v, want %v", err, errExitWithoutShutdown)
	}
}

func TestRequestsAfterShutdownAreInvalid(t *testing.T) {
	client, _ := startServer(t)
	ctx := context.Background()
	if _, err := client.Call(ctx, protocol.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}
	var result any
	_, err := client.Call(ctx, protocol.MethodTextDocumentHover, protocol.HoverParams{}, &result)
	var rpcErr *jsonrpc2.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc2.InvalidRequest {
		t.Fatalf("hover after shutdown = %v, want an InvalidRequest error", err)
	}
}

func TestServerStopsWhenTheEditorDisconnects(t *testing.T) {
	client, done := startServer(t)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitForServer(t, done)
}
