package main

// Client-name cache (audit finding #9).

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

// --- #9: client-name cache --------------------------------------------------

func TestClientCacheNegativeCachingMakesOneFailingRequest(t *testing.T) {
	var clientCalls atomic.Int32
	newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/client" {
			clientCalls.Add(1)
			rollupForbidden(w)
			return
		}
		http.NotFound(w, r)
	})

	items := make([]interface{}, 25)
	for i := range items {
		items[i] = map[string]interface{}{"device_id": fmt.Sprintf("d_%012d", i), "client_id": "c_cccccccccccc"}
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = enrichWithClientName(items)
		}()
	}
	wg.Wait()
	enriched := enrichWithClientName(items).([]interface{})
	if got := clientCalls.Load(); got != 1 {
		t.Fatalf("expected one failing /v1/client request for 125 lookups, got %d", got)
	}
	if name := enriched[0].(map[string]interface{})["client_name"]; name != "" {
		t.Errorf("client_name should be empty when the cache can't load, got %v", name)
	}
	// An API-provided name is not clobbered by the failed cache.
	kept := enrichWithClientName(map[string]interface{}{"client_id": "c_cccccccccccc", "client_name": "From API"}).(map[string]interface{})
	if kept["client_name"] != "From API" {
		t.Errorf("existing client_name overwritten: %v", kept["client_name"])
	}
}

func TestClientCachePaginatesAndServesFromCache(t *testing.T) {
	var clientCalls atomic.Int32
	newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/client" {
			http.NotFound(w, r)
			return
		}
		clientCalls.Add(1)
		if r.URL.Query().Get("limit") != "50" {
			t.Errorf("client cache must page with limit=50 (API max), got %q", r.URL.RawQuery)
		}
		if r.URL.Query().Get("offset") == "50" {
			rollupJSON(w, 200, rollupPage([]string{`{"client_id":"c_lastpage0001","name":"Last Page Co"}`}, 0))
			return
		}
		page := []string{}
		for i := 0; i < 50; i++ {
			page = append(page, fmt.Sprintf(`{"client_id":"c_%011d","name":"Client %d"}`, i, i))
		}
		rollupJSON(w, 200, rollupPage(page, 50))
	})

	if got := getClientName("c_lastpage0001"); got != "Last Page Co" {
		t.Fatalf("client on page 2 not cached: %q", got)
	}
	for i := 0; i < 10; i++ {
		_ = getClientName("c_00000000003")
	}
	if got := clientCalls.Load(); got != 2 {
		t.Errorf("expected 2 page requests then cache hits, got %d requests", got)
	}
}
