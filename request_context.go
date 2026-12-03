package main

// Per-tool-call context plumbing. The ToolHandler / OperationHandler
// signatures stay map-in/string-out; adaptToolHandler derives one context
// per tools/call from the host request (so a cancelled call stops issuing
// Slide requests) with a single deadline, and passes it to handlers under
// args[ctxArgKey]. Handlers read it back with requestContext(args).

import (
	"context"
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
	ctx, cancel := context.WithTimeout(parent, toolCallTimeout)
	out := make(map[string]interface{}, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	out[ctxArgKey] = ctx
	return out, cancel
}
