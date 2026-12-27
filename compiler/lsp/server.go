package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/lsp/analysis"
	"github.com/akonwi/ard/compiler/toolchain"
)

// stdio wraps os.Stdin and os.Stdout into a single io.ReadWriteCloser.
type stdio struct {
	io.ReadCloser
	io.WriteCloser
}

func (s *stdio) Close() error {
	err1 := s.ReadCloser.Close()
	err2 := s.WriteCloser.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

type diagnosticJob struct {
	ctx    context.Context
	cancel context.CancelFunc
	timer  *time.Timer
}

// Server is the Ard LSP server.
type Server struct {
	cache                    *DocumentCache
	handlers                 map[string]jsonrpc2.Handler
	conn                     jsonrpc2.Conn
	projectRoot              string
	watchFilesDynamicSupport bool
	workDoneProgressSupport  bool

	// lifecycleMu guards the shutdown and exit requests the editor has sent.
	lifecycleMu       sync.Mutex
	shutdownRequested bool
	exitRequested     bool

	// documentStateMu makes DocumentCache metadata and analysis workspace
	// overlays transition as one state for concurrent snapshot capture.
	documentStateMu sync.Mutex

	engineMu  sync.Mutex
	engine    *analysis.Engine
	workspace *analysis.Workspace

	// requestTimeout bounds any single feature request so a runaway analysis
	// cannot hang the editor. Zero disables the watchdog (tests).
	requestTimeout time.Duration

	diagnosticsMu        sync.Mutex
	diagnosticJobs       map[uri.URI]*diagnosticJob
	diagnosticsDelay     time.Duration
	diagnosticsPublisher func(context.Context, uri.URI)
	diagnosticsAnalyzer  diagnosticAnalyzer
}

// NewServer creates a new Ard LSP server.
func NewServer() *Server {
	s := &Server{
		cache:                NewDocumentCache(),
		handlers:             make(map[string]jsonrpc2.Handler),
		diagnosticJobs:       make(map[uri.URI]*diagnosticJob),
		diagnosticsDelay:     100 * time.Millisecond,
		requestTimeout:       5 * time.Second,
		diagnosticsPublisher: nil,
		diagnosticsAnalyzer:  nil,
	}
	s.diagnosticsPublisher = s.publishDiagnostics
	s.registerHandlers()
	return s
}

// errExitWithoutShutdown is what Run returns when the editor sends exit
// without shutdown first; the LSP specification asks for exit code 1 then.
var errExitWithoutShutdown = errors.New("the editor sent exit without shutdown")

// Run starts the LSP server on stdin/stdout and blocks until the editor sends
// exit or the connection closes.
func (s *Server) Run(ctx context.Context) error {
	return s.serve(ctx, &stdio{
		ReadCloser:  os.Stdin,
		WriteCloser: os.Stdout,
	})
}

// serve runs the server over rwc until the editor sends exit or the
// connection closes. After exit it returns nil if shutdown came first and
// errExitWithoutShutdown otherwise.
func (s *Server) serve(ctx context.Context, rwc io.ReadWriteCloser) error {
	stream := resilientStream{inner: jsonrpc2.NewStream(rwc)}
	conn := jsonrpc2.NewConn(stream)
	s.conn = conn

	conn.Go(ctx, s.jsonRPCHandler())
	<-conn.Done()

	s.lifecycleMu.Lock()
	exited, shutdown := s.exitRequested, s.shutdownRequested
	s.lifecycleMu.Unlock()
	if exited {
		if shutdown {
			return nil
		}
		return errExitWithoutShutdown
	}
	return conn.Err()
}

// resilientStream keeps the server alive across malformed message bodies.
//
// The jsonrpc2 connection treats every stream read error as fatal, but the
// error classes differ: a body that fails to decode was still fully consumed
// (io.ReadFull ran before DecodeMessage), so the stream remains
// frame-aligned and the connection is healthy. Per the JSON-RPC spec such
// input should not end the session. Header/framing errors leave the stream
// position unknown and IO errors mean the client is gone; both stay fatal.
//
// Skipped messages are logged. A malformed *request* (vs notification) gets
// no response, so the client owns that id's timeout; the library cannot
// express the spec's null-id ParseError response.
type resilientStream struct {
	inner jsonrpc2.Stream
}

func (r resilientStream) Read(ctx context.Context) (jsonrpc2.Message, int64, error) {
	for {
		msg, n, err := r.inner.Read(ctx)
		if err == nil {
			return msg, n, nil
		}
		if isRecoverableStreamError(err) {
			fmt.Fprintf(os.Stderr, "ard-lsp: skipping malformed message: %v\n", err)
			continue
		}
		return nil, n, err
	}
}

func (r resilientStream) Write(ctx context.Context, msg jsonrpc2.Message) (int64, error) {
	return r.inner.Write(ctx, msg)
}

func (r resilientStream) Close() error {
	return r.inner.Close()
}

// isRecoverableStreamError matches body-decode failures, the only read
// error class that leaves the stream frame-aligned (this invariant holds
// for the header-framed NewStream, which is what Run uses: the body is
// fully consumed by io.ReadFull before DecodeMessage runs). Two shapes:
// invalid JSON (untyped; matched by the stable message prefix, pinned by a
// real-stream test) and valid JSON with neither method nor id
// (jsonrpc2.ErrInvalidRequest).
func isRecoverableStreamError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jsonrpc2.ErrInvalidRequest) {
		return true
	}
	return strings.HasPrefix(err.Error(), "unmarshaling jsonrpc message")
}

func (s *Server) jsonRPCHandler() jsonrpc2.Handler {
	return protocol.CancelHandler(
		s.concurrentRequestHandler(
			jsonrpc2.ReplyHandler(jsonrpc2.Handler(s.dispatch)),
		),
	)
}

// concurrentRequestHandler runs feature requests concurrently while preserving
// lifecycle and document-sync ordering on the reader goroutine. Every spawned
// request is panic-guarded and watchdog-bounded: a panic or deadline yields an
// LSP error reply instead of a dead server or a hung editor.
func (s *Server) concurrentRequestHandler(handler jsonrpc2.Handler) jsonrpc2.Handler {
	return func(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
		if handleRequestInline(req.Method()) {
			return handler(ctx, reply, req)
		}

		go func() {
			var once sync.Once
			guardedReply := func(ctx context.Context, result interface{}, err error) error {
				var replyErr error
				once.Do(func() { replyErr = reply(ctx, result, err) })
				return replyErr
			}

			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintf(os.Stderr, "ard-lsp panic in %s: %v\n%s", req.Method(), r, debug.Stack())
					_ = guardedReply(ctx, nil, fmt.Errorf("internal server error handling %s", req.Method()))
				}
			}()

			if s.requestTimeout <= 0 {
				_ = handler(ctx, guardedReply, req)
				return
			}

			reqCtx, cancel := context.WithTimeout(ctx, s.requestTimeout)
			defer cancel()

			done := make(chan struct{})
			go func() {
				defer func() {
					if r := recover(); r != nil {
						fmt.Fprintf(os.Stderr, "ard-lsp panic in %s: %v\n%s", req.Method(), r, debug.Stack())
						_ = guardedReply(ctx, nil, fmt.Errorf("internal server error handling %s", req.Method()))
					}
					close(done)
				}()
				_ = handler(reqCtx, guardedReply, req)
			}()

			select {
			case <-done:
			case <-reqCtx.Done():
				if ctx.Err() != nil {
					// The client cancelled the request; reply with the LSP
					// cancellation error rather than a fake timeout.
					_ = guardedReply(ctx, nil, protocol.ErrRequestCancelled)
					return
				}
				fmt.Fprintf(os.Stderr, "ard-lsp watchdog: %s exceeded %s\n", req.Method(), s.requestTimeout)
				_ = guardedReply(ctx, nil, fmt.Errorf("%s timed out after %s", req.Method(), s.requestTimeout))
			}
		}()
		return nil
	}
}

func handleRequestInline(method string) bool {
	switch method {
	case protocol.MethodInitialize,
		protocol.MethodInitialized,
		protocol.MethodShutdown,
		protocol.MethodExit,
		protocol.MethodTextDocumentDidOpen,
		protocol.MethodTextDocumentDidChange,
		protocol.MethodTextDocumentDidSave,
		protocol.MethodTextDocumentDidClose,
		protocol.MethodWorkspaceDidChangeWatchedFiles:
		return true
	default:
		return false
	}
}

// dispatch routes incoming LSP requests and notifications to registered handlers.
// dispatch routes a message to its handler. It never returns a non-nil
// error: the jsonrpc2 connection kills the whole session on any handler
// error, so failures are replied (when possible) and logged instead. The
// only acceptable ways for the server to exit are client disconnect, the
// exit notification, and stream desync.
func (s *Server) dispatch(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	method := req.Method()
	replied := false
	safeReply := func(ctx context.Context, result interface{}, replyErr error) error {
		replied = true
		return reply(ctx, result, replyErr)
	}

	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "ard-lsp panic handling %s: %v\n%s", method, r, debug.Stack())
			if !replied {
				_ = safeReply(ctx, nil, fmt.Errorf("internal server error handling %s: %v", method, r))
			}
		}
	}()

	if method != protocol.MethodExit && s.afterShutdown() {
		if _, isCall := req.(*jsonrpc2.Call); isCall {
			_ = safeReply(ctx, nil, fmt.Errorf("%w: the server is shutting down", jsonrpc2.ErrInvalidRequest))
		}
		return nil
	}

	var err error
	if handler, ok := s.handlers[method]; ok {
		err = handler(ctx, safeReply, req)
	} else {
		err = jsonrpc2.MethodNotFoundHandler(ctx, safeReply, req)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "ard-lsp error handling %s: %v\n", method, err)
	}
	return nil
}

// registerHandlers registers all LSP method handlers.
func (s *Server) registerHandlers() {
	// Lifecycle
	s.handlers[protocol.MethodInitialize] = s.handleInitialize
	s.handlers[protocol.MethodInitialized] = s.handleInitialized
	s.handlers[protocol.MethodShutdown] = s.handleShutdown
	s.handlers[protocol.MethodExit] = s.handleExit

	// Document synchronization
	s.handlers[protocol.MethodTextDocumentDidOpen] = s.handleDidOpen
	s.handlers[protocol.MethodTextDocumentDidChange] = s.handleDidChange
	s.handlers[protocol.MethodTextDocumentDidSave] = s.handleDidSave
	s.handlers[protocol.MethodTextDocumentDidClose] = s.handleDidClose
	s.handlers[protocol.MethodWorkspaceDidChangeWatchedFiles] = s.handleDidChangeWatchedFiles

	// Language features
	s.handlers[protocol.MethodTextDocumentHover] = s.handleHover
	s.handlers[protocol.MethodTextDocumentDefinition] = s.handleDefinition
	s.handlers[protocol.MethodTextDocumentReferences] = s.handleReferences
	s.handlers[protocol.MethodTextDocumentDocumentSymbol] = s.handleDocumentSymbol
	s.handlers[protocol.MethodTextDocumentCompletion] = s.handleCompletion
	s.handlers[protocol.MethodTextDocumentFormatting] = s.handleFormatting
	s.handlers[protocol.MethodTextDocumentCodeAction] = s.handleCodeAction
	s.handlers[protocol.MethodTextDocumentSignatureHelp] = s.handleSignatureHelp
	s.handlers[protocol.MethodTextDocumentDocumentHighlight] = s.handleDocumentHighlight
	s.handlers[protocol.MethodTextDocumentRename] = s.handleRename
	s.handlers[protocol.MethodTextDocumentPrepareRename] = s.handlePrepareRename
}

//-------------------------------------------------------------------------
// Lifecycle handlers
//-------------------------------------------------------------------------

func (s *Server) handleInitialize(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.InitializeParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	// Detect project root from workspace folders or root URI. Guarded by
	// engineMu because feature goroutines read it through workspaceFor.
	s.engineMu.Lock()
	if len(params.WorkspaceFolders) > 0 {
		s.projectRoot = string(params.WorkspaceFolders[0].URI)
	} else if params.RootURI != "" {
		s.projectRoot = string(params.RootURI)
	}
	s.watchFilesDynamicSupport = params.Capabilities.Workspace != nil && params.Capabilities.Workspace.DidChangeWatchedFiles != nil && params.Capabilities.Workspace.DidChangeWatchedFiles.DynamicRegistration
	s.workDoneProgressSupport = params.Capabilities.Window != nil && params.Capabilities.Window.WorkDoneProgress
	s.engineMu.Unlock()

	result := &protocol.InitializeResult{
		Capabilities: protocol.ServerCapabilities{
			TextDocumentSync:       protocol.TextDocumentSyncKindIncremental,
			HoverProvider:          true,
			DefinitionProvider:     true,
			ReferencesProvider:     true,
			DocumentSymbolProvider: true,
			CompletionProvider: &protocol.CompletionOptions{
				TriggerCharacters: []string{".", ":", "/"},
			},
			SignatureHelpProvider: &protocol.SignatureHelpOptions{
				TriggerCharacters:   []string{"(", ",", ":"},
				RetriggerCharacters: []string{",", ":"},
			},
			DocumentHighlightProvider:  true,
			DocumentFormattingProvider: true,
			CodeActionProvider:         true,
			RenameProvider:             &protocol.RenameOptions{PrepareProvider: true},
		},
		ServerInfo: &protocol.ServerInfo{
			Name:    "ard-lsp",
			Version: "0.1.0",
		},
	}

	return reply(ctx, result, nil)
}

func (s *Server) handleInitialized(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	if s.conn != nil {
		// Show a download of the Go toolchain in the editor, and start it now
		// rather than in the middle of the first request that needs Go
		// (ADR 0090). Requests that need it meanwhile wait for it.
		s.engineMu.Lock()
		workDone := s.workDoneProgressSupport
		s.engineMu.Unlock()
		toolchain.SetProgress(newToolchainProgress(s.conn, workDone))
		go func() { _, _ = toolchain.Current() }()
	}
	if s.watchFilesDynamicSupport && s.conn != nil {
		// client/registerCapability is a request. Calling it on the JSON-RPC
		// reader deadlocks: conn.run cannot deliver the response while this
		// handler is still on the stack. Clients that advertise dynamic
		// registration (Zed does) then die at startup with "all goroutines are
		// asleep".
		conn := s.conn
		root := s.projectRootPath()
		go s.registerWatchedFiles(ctx, conn, root)
	}
	return reply(ctx, nil, nil)
}

func (s *Server) registerWatchedFiles(ctx context.Context, conn jsonrpc2.Conn, root string) {
	watchers := []protocol.FileSystemWatcher{{GlobPattern: "**/*"}}
	if root != "" {
		if project, err := checker.FindProjectRoot(root); err == nil {
			dependencyRoots := make([]string, 0, len(project.Packages))
			for _, pkg := range project.Packages {
				if pkg.RootPath != "" && filepath.Clean(pkg.RootPath) != filepath.Clean(project.RootPath) {
					dependencyRoots = append(dependencyRoots, pkg.RootPath)
				}
			}
			sort.Strings(dependencyRoots)
			for _, dependencyRoot := range dependencyRoots {
				watchers = append(watchers, protocol.FileSystemWatcher{GlobPattern: filepath.ToSlash(filepath.Join(dependencyRoot, "**", "*"))})
			}
		}
	}
	options := protocol.DidChangeWatchedFilesRegistrationOptions{Watchers: watchers}
	params := protocol.RegistrationParams{Registrations: []protocol.Registration{{
		ID:              "ard-embedded-resources",
		Method:          protocol.MethodWorkspaceDidChangeWatchedFiles,
		RegisterOptions: options,
	}}}
	// Bound a client that never answers so the goroutine cannot leak for the
	// life of the process. Shutdown still cancels via ctx.
	regCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var result any
	if _, err := conn.Call(regCtx, protocol.MethodClientRegisterCapability, params, &result); err != nil {
		fmt.Fprintf(os.Stderr, "ard-lsp: could not register embedded resource watcher: %v\n", err)
	}
}

func (s *Server) handleShutdown(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	s.lifecycleMu.Lock()
	s.shutdownRequested = true
	s.lifecycleMu.Unlock()
	return reply(ctx, nil, nil)
}

// handleExit ends the connection, which makes Run return. It runs on the
// JSON-RPC reader, and closing the stream from there stops the read loop.
func (s *Server) handleExit(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	s.lifecycleMu.Lock()
	s.exitRequested = true
	s.lifecycleMu.Unlock()
	err := reply(ctx, nil, nil)
	if s.conn != nil {
		_ = s.conn.Close()
	}
	return err
}

// afterShutdown reports whether the editor has sent shutdown. Requests other
// than exit are then invalid.
func (s *Server) afterShutdown() bool {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.shutdownRequested
}

func (s *Server) scheduleDiagnostics(docURI uri.URI) {
	ctx, cancel := context.WithCancel(context.Background())
	job := &diagnosticJob{ctx: ctx, cancel: cancel}
	s.diagnosticsMu.Lock()
	if previous := s.diagnosticJobs[docURI]; previous != nil {
		previous.cancel()
		if previous.timer != nil {
			previous.timer.Stop()
		}
	}
	s.diagnosticJobs[docURI] = job
	if s.diagnosticsDelay > 0 {
		job.timer = time.AfterFunc(s.diagnosticsDelay, func() {
			s.runDiagnostics(docURI, job)
		})
		s.diagnosticsMu.Unlock()
		return
	}
	s.diagnosticsMu.Unlock()
	go s.runDiagnostics(docURI, job)
}

func (s *Server) scheduleDiagnosticsForOpenDocuments() {
	for _, doc := range s.cache.Snapshot() {
		s.scheduleDiagnostics(doc.URI)
	}
}

func (s *Server) scheduleDiagnosticsForAffectedOpenDocuments(changedURI uri.URI) {
	changedPath, err := filePathFromURI(changedURI)
	if err != nil {
		s.scheduleDiagnosticsForOpenDocuments()
		return
	}
	docs := s.cache.Snapshot()
	paths := make([]string, 0, len(docs))
	uriByPath := make(map[string]uri.URI, len(docs))
	for _, doc := range docs {
		path, err := filePathFromURI(doc.URI)
		if err != nil {
			s.scheduleDiagnosticsForOpenDocuments()
			return
		}
		path = filepath.Clean(path)
		paths = append(paths, path)
		uriByPath[path] = doc.URI
	}
	affected, complete := s.workspaceFor(changedPath).Engine().AffectedFiles(changedPath, paths)
	if !complete {
		s.scheduleDiagnosticsForOpenDocuments()
		return
	}
	for _, path := range affected {
		s.scheduleDiagnostics(uriByPath[path])
	}
}

func (s *Server) runDiagnostics(docURI uri.URI, job *diagnosticJob) {
	s.diagnosticsMu.Lock()
	if s.diagnosticJobs[docURI] != job {
		s.diagnosticsMu.Unlock()
		return
	}
	job.timer = nil
	s.diagnosticsMu.Unlock()
	defer func() {
		job.cancel()
		s.diagnosticsMu.Lock()
		if s.diagnosticJobs[docURI] == job {
			delete(s.diagnosticJobs, docURI)
		}
		s.diagnosticsMu.Unlock()
	}()
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "ard-lsp panic publishing diagnostics for %s: %v\n%s", docURI, r, debug.Stack())
		}
	}()
	if job.ctx.Err() != nil {
		return
	}
	publisher := s.diagnosticsPublisher
	if publisher == nil {
		publisher = s.publishDiagnostics
	}
	publisher(job.ctx, docURI)
}

//-------------------------------------------------------------------------
// Document sync handlers
//-------------------------------------------------------------------------

type didChangeParams struct {
	TextDocument   protocol.VersionedTextDocumentIdentifier `json:"textDocument"`
	ContentChanges []documentContentChange                  `json:"contentChanges"`
}

type documentContentChange struct {
	Range       *protocol.Range `json:"range,omitempty"`
	RangeLength *uint32         `json:"rangeLength,omitempty"`
	Text        string          `json:"text"`
}

func (s *Server) handleDidOpen(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidOpenTextDocumentParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	s.documentStateMu.Lock()
	s.cache.Open(
		params.TextDocument.URI,
		string(params.TextDocument.LanguageID),
		params.TextDocument.Version,
		params.TextDocument.Text,
	)
	s.syncOverlay(params.TextDocument.URI, params.TextDocument.Text)
	s.documentStateMu.Unlock()
	s.scheduleDiagnosticsForOpenDocuments()

	return reply(ctx, nil, nil)
}

func (s *Server) handleDidChange(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params didChangeParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	s.documentStateMu.Lock()
	var changeErr error
	if len(params.ContentChanges) > 0 {
		doc := s.cache.Get(params.TextDocument.URI)
		if doc != nil {
			updated, err := applyDocumentChanges(doc.Text, params.ContentChanges)
			if err != nil {
				changeErr = err
			} else {
				s.cache.Update(params.TextDocument.URI, params.TextDocument.Version, updated)
				s.syncOverlay(params.TextDocument.URI, updated)
			}
		}
	}
	s.documentStateMu.Unlock()
	if changeErr != nil {
		return reply(ctx, nil, fmt.Errorf("invalid document change: %w", changeErr))
	}

	s.scheduleDiagnosticsForAffectedOpenDocuments(params.TextDocument.URI)

	return reply(ctx, nil, nil)
}

func (s *Server) handleDidSave(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	return reply(ctx, nil, nil)
}

func (s *Server) handleDidChangeWatchedFiles(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidChangeWatchedFilesParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}
	if len(params.Changes) > 0 {
		s.scheduleDiagnosticsForOpenDocuments()
	}
	return reply(ctx, nil, nil)
}

func (s *Server) handleDidClose(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidCloseTextDocumentParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	s.documentStateMu.Lock()
	s.cache.Close(params.TextDocument.URI)
	s.dropOverlay(params.TextDocument.URI)
	s.documentStateMu.Unlock()
	s.scheduleDiagnostics(params.TextDocument.URI)
	s.scheduleDiagnosticsForOpenDocuments()

	return reply(ctx, nil, nil)
}

//-------------------------------------------------------------------------
// Language feature handlers (stubs)
//-------------------------------------------------------------------------

func (s *Server) handleHover(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.HoverParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, nil, nil)
	}

	// Recover from panics in hover computation so the LSP server stays alive.
	var info *hoverInfo
	func() {
		defer func() {
			if r := recover(); r != nil {
				info = nil
			}
		}()
		if _, ok := docFilePath(doc); !ok {
			return
		}
		// The span table is authoritative (ADR 0043); nil means no hover.
		info = s.hoverFromSpans(ctx, params.TextDocument.URI, params.Position)
	}()

	if info == nil || info.content == "" {
		return reply(ctx, nil, nil)
	}

	result := &protocol.Hover{
		Contents: protocol.MarkupContent{
			Kind:  protocol.Markdown,
			Value: info.content,
		},
	}

	return reply(ctx, result, nil)
}

func (s *Server) handleDefinition(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DefinitionParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, []protocol.Location{}, nil)
	}

	var locations []protocol.Location
	func() {
		defer func() {
			if r := recover(); r != nil {
				locations = []protocol.Location{}
			}
		}()
		if _, ok := docFilePath(doc); !ok {
			return
		}
		// The span table is authoritative (ADR 0043); empty means not found.
		locations = s.definitionFromSpans(ctx, params.TextDocument.URI, params.Position)
	}()
	if locations == nil {
		locations = []protocol.Location{}
	}

	return reply(ctx, locations, nil)
}

func (s *Server) handleReferences(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.ReferenceParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, []protocol.Location{}, nil)
	}

	if _, ok := docFilePath(doc); !ok {
		return reply(ctx, []protocol.Location{}, nil)
	}
	locations, err := s.referencesFromSpans(ctx, params.TextDocument.URI, params.Position, params.Context.IncludeDeclaration)
	if err != nil {
		return reply(ctx, nil, fmt.Errorf("find references: %w", err))
	}
	if locations == nil {
		locations = []protocol.Location{}
	}

	return reply(ctx, locations, nil)
}

func (s *Server) handleDocumentSymbol(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DocumentSymbolParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}
	_ = params

	return reply(ctx, []protocol.SymbolInformation{}, nil)
}

func (s *Server) handleCompletion(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.CompletionParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, &protocol.CompletionList{IsIncomplete: false, Items: []protocol.CompletionItem{}}, nil)
	}

	items := []protocol.CompletionItem{}
	func() {
		defer func() {
			if r := recover(); r != nil {
				items = []protocol.CompletionItem{}
			}
		}()
		filePath, ok := docFilePath(doc)
		if !ok {
			return
		}
		items = s.completionFromSpans(ctx, params.TextDocument.URI, doc.Text, params.Position)
		if len(items) == 0 {
			// Import-path completion is parse/filesystem based and stays on
			// its own dedicated path.
			projectRoot := s.workspaceFor(filePath).Engine().ProjectRoot()
			items = computeImportCompletionsWithRoot(doc.Text, filePath, projectRoot, params.Position)
		}
	}()
	if items == nil {
		items = []protocol.CompletionItem{}
	}

	return reply(ctx, &protocol.CompletionList{
		IsIncomplete: false,
		Items:        items,
	}, nil)
}

func fullDocumentEdit(oldText string, newText string) protocol.TextEdit {
	lines := strings.Count(oldText, "\n")
	endChar := 0
	if lastLineStart := strings.LastIndex(oldText, "\n"); lastLineStart >= 0 {
		endChar = len(oldText) - lastLineStart - 1
	} else {
		endChar = len(oldText)
	}
	return protocol.TextEdit{
		Range: protocol.Range{
			Start: protocol.Position{Line: 0, Character: 0},
			End:   protocol.Position{Line: uint32(lines), Character: uint32(endChar)},
		},
		NewText: newText,
	}
}

func (s *Server) handleFormatting(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DocumentFormattingParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, []protocol.TextEdit{}, nil)
	}

	filePath, ok := docFilePath(doc)
	if !ok {
		return reply(ctx, []protocol.TextEdit{}, nil)
	}
	formatted, err := formatSource(doc.Text, filePath)
	if err != nil || formatted == doc.Text {
		return reply(ctx, []protocol.TextEdit{}, nil)
	}

	return reply(ctx, []protocol.TextEdit{fullDocumentEdit(doc.Text, string(formatted))}, nil)
}

func (s *Server) handleCodeAction(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.CodeActionParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	if len(params.Context.Only) > 0 {
		allowed := false
		for _, kind := range params.Context.Only {
			if kind == protocol.Source || kind == protocol.SourceOrganizeImports {
				allowed = true
				break
			}
		}
		if !allowed {
			return reply(ctx, []protocol.CodeAction{}, nil)
		}
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, []protocol.CodeAction{}, nil)
	}
	filePath, ok := docFilePath(doc)
	if !ok {
		return reply(ctx, []protocol.CodeAction{}, nil)
	}
	formatted, err := formatSource(doc.Text, filePath)
	if err != nil || formatted == doc.Text {
		return reply(ctx, []protocol.CodeAction{}, nil)
	}

	action := protocol.CodeAction{
		Title:       "Remove unused imports",
		Kind:        protocol.SourceOrganizeImports,
		IsPreferred: true,
		Edit: &protocol.WorkspaceEdit{Changes: map[protocol.DocumentURI][]protocol.TextEdit{
			params.TextDocument.URI: {fullDocumentEdit(doc.Text, string(formatted))},
		}},
	}
	return reply(ctx, []protocol.CodeAction{action}, nil)
}

func (s *Server) handleSignatureHelp(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.SignatureHelpParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, nil, nil)
	}

	var help *protocol.SignatureHelp
	func() {
		defer func() {
			if r := recover(); r != nil {
				help = nil
			}
		}()
		if _, ok := docFilePath(doc); !ok {
			return
		}
		help = s.signatureHelpFromSpans(ctx, params.TextDocument.URI, doc.Text, params.Position)
	}()

	return reply(ctx, help, nil)
}

func (s *Server) handleDocumentHighlight(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DocumentHighlightParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}

	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, []protocol.DocumentHighlight{}, nil)
	}

	if _, ok := docFilePath(doc); !ok {
		return reply(ctx, []protocol.DocumentHighlight{}, nil)
	}
	highlights := s.highlightsFromSpans(ctx, params.TextDocument.URI, params.Position)
	if highlights == nil {
		highlights = []protocol.DocumentHighlight{}
	}
	return reply(ctx, highlights, nil)
}

func (s *Server) handlePrepareRename(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.PrepareRenameParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}
	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, nil, nil)
	}
	if _, ok := docFilePath(doc); !ok {
		return reply(ctx, nil, nil)
	}
	rng := s.prepareRenameFromSpans(ctx, params.TextDocument.URI, params.Position)
	return reply(ctx, rng, nil)
}

func (s *Server) handleRename(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.RenameParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("%s: %w", jsonrpc2.ErrParse, err))
	}
	doc := s.cache.Get(params.TextDocument.URI)
	if doc == nil {
		return reply(ctx, nil, nil)
	}
	if _, ok := docFilePath(doc); !ok {
		return reply(ctx, nil, nil)
	}
	edit, err := s.renameFromSpans(ctx, params.TextDocument.URI, params.Position, params.NewName)
	if err != nil {
		return reply(ctx, nil, fmt.Errorf("rename: %w", err))
	}
	return reply(ctx, edit, nil)
}
