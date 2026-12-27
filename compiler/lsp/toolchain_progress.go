package lsp

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

// toolchainProgress shows a download of the Go toolchain in the editor
// (ADR 0090): as work-done progress when the client supports it, otherwise as
// log messages.
//
// Begin and End are called on whichever goroutine resolves the toolchain,
// which may hold analysis locks that the JSON-RPC reader needs. They never
// wait: messages go out from a goroutine per download, so creating the
// progress token, which is a request, cannot stall the reader.
type toolchainProgress struct {
	conn     jsonrpc2.Conn
	workDone bool

	mu      sync.Mutex
	started int
	ended   chan error
}

func newToolchainProgress(conn jsonrpc2.Conn, workDone bool) *toolchainProgress {
	return &toolchainProgress{conn: conn, workDone: workDone}
}

func (p *toolchainProgress) Begin(title string) {
	ended := make(chan error, 1)
	p.mu.Lock()
	p.started++
	token := protocol.NewProgressToken(fmt.Sprintf("ard-toolchain-%d", p.started))
	p.ended = ended
	p.mu.Unlock()
	go p.report(token, title, ended)
}

func (p *toolchainProgress) End(err error) {
	p.mu.Lock()
	ended := p.ended
	p.ended = nil
	p.mu.Unlock()
	if ended != nil {
		ended <- err
	}
}

func (p *toolchainProgress) report(token *protocol.ProgressToken, title string, ended <-chan error) {
	ctx := context.Background()
	if p.workDone && p.createToken(ctx, token) {
		_ = p.conn.Notify(ctx, protocol.MethodProgress, &protocol.ProgressParams{
			Token: *token,
			Value: &protocol.WorkDoneProgressBegin{Kind: protocol.WorkDoneProgressKindBegin, Title: title},
		})
		message := "Done"
		if err := <-ended; err != nil {
			message = "Failed: " + err.Error()
		}
		_ = p.conn.Notify(ctx, protocol.MethodProgress, &protocol.ProgressParams{
			Token: *token,
			Value: &protocol.WorkDoneProgressEnd{Kind: protocol.WorkDoneProgressKindEnd, Message: message},
		})
		return
	}
	p.log(ctx, protocol.MessageTypeInfo, title+"...")
	if err := <-ended; err != nil {
		p.log(ctx, protocol.MessageTypeError, "Could not download Go: "+err.Error())
	}
}

// createToken asks the editor to show progress for token. An editor that
// does not answer in time gets log messages instead.
func (p *toolchainProgress) createToken(ctx context.Context, token *protocol.ProgressToken) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := p.conn.Call(ctx, protocol.MethodWorkDoneProgressCreate, &protocol.WorkDoneProgressCreateParams{Token: *token}, nil)
	return err == nil
}

func (p *toolchainProgress) log(ctx context.Context, kind protocol.MessageType, message string) {
	_ = p.conn.Notify(ctx, protocol.MethodWindowLogMessage, &protocol.LogMessageParams{Type: kind, Message: message})
}
