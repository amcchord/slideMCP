package main

// Shared plumbing for the multi-request rollups (slide_overview,
// slide_backups status_for_*, slide_alerts triage, name_hint candidate
// lists): capped pagination, a single place to pick the request context,
// and partial-failure reporting so a sub-request error is never silently
// rendered as "zero alerts" or "no backups".

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"
)

const (
	// slideMaxPageSize is the API's maximum `limit` for every list endpoint.
	slideMaxPageSize = 50
	// rollupFanOutWorkers bounds concurrent per-entity requests (one per
	// agent in status_for_*). The API refills 10 requests/s from a pool of
	// 50 per token, so a handful of workers stays well inside the budget.
	rollupFanOutWorkers = 4
)

// requestContextFor returns the context a handler's API fan-out runs
// under. Today every request still gets its own apiOperationTimeout budget
// below a background context; once the dispatcher threads the host's
// request context through args (audit finding #17) this is the single line
// to change so cancelled tool calls stop their fan-outs.
func requestContextFor(_ map[string]interface{}) context.Context {
	return context.Background()
}

// apiGetContext issues one GET with the standard per-request budget,
// bounded by ctx.
func apiGetContext(ctx context.Context, endpoint string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, apiOperationTimeout)
	defer cancel()
	return makeAPIRequestContext(reqCtx, http.MethodGet, endpoint, nil)
}

// fetchPaginatedUpTo walks Slide's limit/offset pagination (50 per page,
// the API maximum) until the API stops returning next_offset or maxItems
// items have been collected. truncated reports that more items exist than
// were returned, so callers can say so instead of presenting a partial
// list as complete. Any offset already present in endpoint is the start.
func fetchPaginatedUpTo[T any](ctx context.Context, endpoint string, maxItems int) (items []T, truncated bool, err error) {
	if maxItems <= 0 {
		maxItems = maxPaginatedEntities
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, false, fmt.Errorf("parse paginated endpoint %q: %w", endpoint, err)
	}
	query := u.Query()
	offset := 0
	if raw := query.Get("offset"); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 0 {
			return nil, false, fmt.Errorf("invalid pagination offset %q in %s", raw, endpoint)
		}
		offset = parsed
	}
	query.Set("limit", strconv.Itoa(slideMaxPageSize))

	items = make([]T, 0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		query.Set("offset", strconv.Itoa(offset))
		u.RawQuery = query.Encode()
		body, requestErr := apiGetContext(ctx, u.String())
		if requestErr != nil {
			return nil, false, requestErr
		}
		var page PaginatedResponse[T]
		if unmarshalErr := json.Unmarshal(body, &page); unmarshalErr != nil {
			return nil, false, fmt.Errorf("parse %s page at offset %d: %w", u.Path, offset, unmarshalErr)
		}
		items = append(items, page.Data...)
		next := page.Pagination.NextOffset
		if len(items) >= maxItems {
			more := len(items) > maxItems || next != nil
			return items[:maxItems], more, nil
		}
		if next == nil || len(page.Data) == 0 {
			return items, false, nil
		}
		if *next <= offset {
			return nil, false, fmt.Errorf("%s returned non-advancing next_offset %d after %d", u.Path, *next, offset)
		}
		offset = *next
	}
}

// rollupError is one failed sub-request inside an otherwise successful
// rollup. Source names what was being fetched (e.g. "alerts",
// "backups:a_0123456789ab") so the model can tell the user exactly which
// part of the answer is missing.
type rollupError struct {
	Source  string `json:"source"`
	Message string `json:"message"`
}

// rollupErrors collects sub-request failures; safe for concurrent use.
type rollupErrors struct {
	mu   sync.Mutex
	list []rollupError
}

// add records err (annotated with the scoped-token permission the endpoint
// needs, when the API answered 403) under source.
func (r *rollupErrors) add(source, permission string, err error) {
	if err == nil {
		return
	}
	if permission != "" {
		err = withTokenPermissionHint(err, permission)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, rollupError{Source: source, Message: err.Error()})
}

func (r *rollupErrors) empty() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.list) == 0
}

// apply marks out as partial and attaches the errors when any sub-request
// failed. Successful rollups carry neither key.
func (r *rollupErrors) apply(out map[string]interface{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.list) == 0 {
		return
	}
	out["partial"] = true
	out["errors"] = append([]rollupError(nil), r.list...)
}

// runParallel runs fn(i) for i in [0,n) on at most workers goroutines and
// waits for all of them.
func runParallel(n, workers int, fn func(i int)) {
	if n <= 0 {
		return
	}
	if workers <= 0 || workers > n {
		workers = n
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for i := range jobs {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}
