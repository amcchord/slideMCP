package main

// Scoped-token permission lookup. Slide API tokens can be created with a
// subset of permissions (and expire after 90 days by default). Each endpoint
// in docs/openapi.json documents the permission it needs; the table in
// permissions_gen.go is generated from the spec so a 401/403 can name the
// exact permission to add instead of a generic "token rejected".
//
// A generated table was chosen over embedding docs/openapi.json and parsing
// it at startup: it adds a few KB instead of ~320 KB to every platform
// binary, costs nothing at launch, and TestEndpointPermissionsMatchSpec
// fails if the table drifts from the cached spec.

//go:generate go run ./scripts/genpermissions -spec docs/openapi.json -out permissions_gen.go

import (
	"strings"
	"sync"
)

// endpointPermission is one generated row: method + path template.
type endpointPermission struct {
	Method     string
	Path       string
	Permission string
}

type compiledPermission struct {
	method     string
	segments   []string // "" marks a {param} segment
	literals   int
	permission string
}

var (
	permissionIndexOnce sync.Once
	permissionIndex     []compiledPermission
)

func compiledPermissions() []compiledPermission {
	permissionIndexOnce.Do(func() {
		permissionIndex = make([]compiledPermission, 0, len(endpointPermissions))
		for _, p := range endpointPermissions {
			segs := strings.Split(strings.Trim(p.Path, "/"), "/")
			literals := 0
			for i, s := range segs {
				if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
					segs[i] = ""
					continue
				}
				literals++
			}
			permissionIndex = append(permissionIndex, compiledPermission{
				method: p.Method, segments: segs, literals: literals, permission: p.Permission,
			})
		}
	})
	return permissionIndex
}

// requiredPermission returns the scoped-token permission Slide documents for
// method + endpoint (query string ignored), or "" when the endpoint is not
// in the spec. Literal segments win over {param} segments, so
// POST /v1/agent/pair resolves to agent:pair rather than a templated route.
func requiredPermission(method, endpoint string) string {
	path := endpoint
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	method = strings.ToUpper(method)

	best, bestLiterals := "", -1
	for _, p := range compiledPermissions() {
		if p.method != method || len(p.segments) != len(segs) {
			continue
		}
		match := true
		for i, s := range p.segments {
			if s == "" {
				if segs[i] == "" {
					match = false
					break
				}
				continue
			}
			if s != segs[i] {
				match = false
				break
			}
		}
		if match && p.literals > bestLiterals {
			best, bestLiterals = p.permission, p.literals
		}
	}
	return best
}
