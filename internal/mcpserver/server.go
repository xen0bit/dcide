// Package mcpserver serves dcide over the Model Context Protocol, so an
// agent (Claude Code, opencode, any MCP client) can ask typed questions of
// text, pictures, video and sound and get calibrated answers, run flows
// and their test sets, and see what model answers.
//
// It runs on stdio (dcide mcp), launched by a client on this machine,
// which may name files by path and glob; or over streamable HTTP at /mcp
// of the daemon's System One API (dcide load --http ADDR), where inputs
// come whole in the request and nothing on the server's disk is read or
// written for a caller.
package mcpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/flow"
)

// LogLevelEnv sets the log level: debug, info, warn or error.
const LogLevelEnv = "DCIDE_LOG_LEVEL"

// NewLogger builds a logger on stderr; over stdio, stdout is the wire.
func NewLogger(level slog.Level) *slog.Logger {
	switch strings.ToLower(os.Getenv(LogLevelEnv)) {
	case "debug":
		level = slog.LevelDebug
	case "info":
		level = slog.LevelInfo
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

// Options configure the server.
type Options struct {
	Version string
	Logger  *slog.Logger
	Backend Backend
	// Local says the client shares this machine and this user: inputs may
	// be named by path or glob, flows and test sets read from files, runs
	// kept in the history and examples copied out. Set it only for stdio.
	Local bool
	// Base is the folder relative paths are relative to (default: the
	// working folder).
	Base string
	// History keeps flow runs (default: flow.DefaultHistory()).
	History *flow.History
	// NoConverters is input.Options' for the inputs a flow's expressions
	// read; what the model reads is the Backend's to refuse.
	NoConverters string
	// Activity is told what agents ask as they do, for the window and the
	// web page to show; nil tells nobody.
	Activity activity.Sink
}

// NewServer builds an MCP server over a backend.
func NewServer(opts Options) *mcp.Server {
	if opts.Logger == nil {
		opts.Logger = NewLogger(slog.LevelWarn)
	}
	if opts.Base == "" {
		opts.Base, _ = os.Getwd()
	}
	if opts.History == nil {
		h := flow.DefaultHistory()
		opts.History = &h
	}
	instr := instructions
	if !opts.Local {
		instr += remoteNote
	}
	t := &tools{opts: opts, log: opts.Logger, server: activity.NewID()}
	server := mcp.NewServer(&mcp.Implementation{
		Name:        "dcide",
		Title:       "dcide",
		Description: "Typed questions about text, pictures, video and sound, answered with calibrated probabilities by a decision model on this machine; and flows of such questions.",
		Version:     opts.Version,
	}, &mcp.ServerOptions{
		Instructions: instr,
		Logger:       opts.Logger,
	})
	if opts.Activity != nil {
		server.AddReceivingMiddleware(t.greet)
	}
	t.register(server)
	t.registerResources(server)
	return server
}

// Serve runs the server over stdio until the client disconnects or ctx
// ends.
func Serve(ctx context.Context, opts Options) error {
	// The stdio transport blocks reading stdin and does not notice ctx
	// ending, so a SIGTERM would leave the process waiting for a client
	// that may never close the pipe. Run it aside and return on whichever
	// comes first.
	errc := make(chan error, 1)
	go func() { errc <- NewServer(opts).Run(ctx, &mcp.StdioTransport{}) }()
	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
		return nil
	}
	// The client closing stdin is how a stdio session ends: not an error.
	if err != nil && (errors.Is(err, io.EOF) || strings.Contains(err.Error(), "EOF") || errors.Is(err, context.Canceled)) {
		return nil
	}
	return err
}

// Handler is the streamable-HTTP endpoint, without auth: the daemon's
// System One API wraps it in its own guards (API keys, the Host check,
// origins, the body limit).
func Handler(opts Options) http.Handler {
	opts.Local = false
	server := NewServer(opts)
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Logger: opts.Logger})
}
