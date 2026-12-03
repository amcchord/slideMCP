package main

// Per-tool-call context plumbing. The ToolHandler / OperationHandler
// signatures stay map-in/string-out; adaptToolHandler derives one context
// per tools/call from the host request (so a cancelled call stops issuing
// Slide requests) with a single deadline, and passes it to handlers under
// args[ctxArgKey]. Handlers read it back with requestContext(args).

import (
	"context"
	"io"
	"sync/atomic"
	"time"
)

// toolCallTimeout bounds one MCP tools/call end to end, including fan-outs
// that issue many Slide requests. Each individual request is additionally
// bounded by apiOperationTimeout.
const toolCallTimeout = 120 * time.Second

// ctxArgKey is the internal args key carrying the tool-call context. Like
// _tool and _resolution it is set after MCP input-schema validation and is
// never serialized into responses.
const ctxArgKey = "_ctx"

// requestContext returns the tool-call context stored in args, or
// context.Background() for callers outside an MCP tools/call (one-shot
// --tool mode, resources, tests). makeAPIRequestAcceptContext still applies
// apiOperationTimeout to every request either way.
func requestContext(args map[string]interface{}) context.Context {
	if args != nil {
		if ctx, ok := args[ctxArgKey].(context.Context); ok && ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

// withToolCallContext returns a shallow copy of args carrying a context
// derived from parent with the per-tool deadline. Copying keeps the
// context out of the SDK's request object.
func withToolCallContext(parent context.Context, args map[string]interface{}) (map[string]interface{}, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	base, stopBase := drainOnHostEOF(parent)
	ctx, cancel := context.WithTimeout(base, toolCallTimeout)
	out := make(map[string]interface{}, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	out[ctxArgKey] = ctx
	return out, func() {
		cancel()
		stopBase()
	}
}

// stdinClosed records that the MCP host closed our stdin. The SDK cancels
// every in-flight request context when input ends, which would abort tool
// calls the host already sent (e.g. `printf '<requests>' | slide-mcp-server`).
var stdinClosed atomic.Bool

// drainOnHostEOF returns a context that follows parent's cancellation -
// an explicit notifications/cancelled or a SIGINT/SIGTERM still stops the
// call - except when the cancellation comes from the host closing stdin.
// Then the call is allowed to finish (still bounded by toolCallTimeout)
// and its response is written before the process exits.
func drainOnHostEOF(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		if !stdinClosed.Load() {
			cancel()
		}
	})
	return ctx, func() {
		stop()
		cancel()
	}
}

// eofFlagReader marks stdinClosed before handing io.EOF to the SDK, so the
// flag is set before the SDK cancels in-flight requests.
type eofFlagReader struct{ r io.Reader }

func (e eofFlagReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		stdinClosed.Store(true)
	}
	return n, err
}
