package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestDrainOnHostEOF pins the cancellation policy for tool calls: an
// explicit cancellation (notifications/cancelled, SIGINT/SIGTERM) stops the
// call, but the host closing stdin lets already-received calls finish.
func TestDrainOnHostEOF(t *testing.T) {
	t.Cleanup(func() { stdinClosed.Store(false) })

	for _, tc := range []struct {
		name        string
		stdinClosed bool
		wantCancel  bool
	}{
		{"explicit cancel propagates", false, true},
		{"stdin EOF drains", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdinClosed.Store(tc.stdinClosed)
			parent, cancelParent := context.WithCancel(context.Background())
			args, done := withToolCallContext(parent, map[string]interface{}{})
			defer done()
			ctx := requestContext(args)

			cancelParent()
			select {
			case <-ctx.Done():
				if !tc.wantCancel {
					t.Fatalf("call context cancelled after stdin EOF: %v", ctx.Err())
				}
			case <-time.After(100 * time.Millisecond):
				if tc.wantCancel {
					t.Fatal("call context not cancelled after explicit cancellation")
				}
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("call context lost its per-call deadline")
			}
		})
	}
}

// TestStdioCompletesCallsSentBeforeEOF drives the real stdio transport the
// way `printf '<requests>' | slide-mcp-server` does: the host writes a slow
// tools/call and immediately closes stdin. The call must still complete with
// a real result instead of "context canceled".
func TestStdioCompletesCallsSentBeforeEOF(t *testing.T) {
	setupTestEnv(t, ToolsSafe)
	t.Cleanup(func() { stdinClosed.Store(false) })

	fake, _ := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		time.Sleep(300 * time.Millisecond) // still in flight when stdin closes
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[],"pagination":{}}`)
	})
	APIBaseURL = fake.URL
	config.BaseURL = fake.URL

	srv, err := buildMCPServer()
	if err != nil {
		t.Fatalf("buildMCPServer: %v", err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"drain-test","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"slide_overview","arguments":{"operation":"health"}}}`,
	}, "\n") + "\n"

	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveStdio(context.Background(), srv, strings.NewReader(input), outW)
		_ = outW.Close()
	}()

	var call map[string]interface{}
	scanner := bufio.NewScanner(outR)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var msg map[string]interface{}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			t.Fatalf("non-JSON line on stdout: %q", scanner.Text())
		}
		if id, _ := msg["id"].(float64); id == 2 {
			call = msg
		}
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serveStdio: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serveStdio did not return after stdin EOF")
	}

	if call == nil {
		t.Fatal("no response for the tools/call sent before EOF")
	}
	result, _ := call["result"].(map[string]interface{})
	if result == nil {
		t.Fatalf("tools/call failed: %v", call["error"])
	}
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("tools/call returned an error after stdin EOF: %v", result["content"])
	}
	if result["structuredContent"] == nil {
		t.Fatal("tools/call result has no structuredContent")
	}
	if text, _ := json.Marshal(result); strings.Contains(string(text), "context canceled") {
		t.Fatalf("health reported a cancelled sub-request after stdin EOF: %s", text)
	}
}
