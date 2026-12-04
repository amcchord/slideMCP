package main

// Regression tests for the spec-conformance fixes (audit group B): delete
// operations return JSON, the WireGuard peer DELETE path, and WG peer writes
// that survive a failed follow-up read.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDeleteOperationsReturnJSON(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		w.WriteHeader(http.StatusNoContent)
	})
	setupTestEnv(t, ToolsFull)
	useTestHTTPServer(t, srv)

	cases := []struct {
		tool, op, path string
		args           map[string]interface{}
	}{
		{"slide_recovery", "delete_wg_peer", "/v1/network/net_012345/wg-peer/wgp_0123456789ab",
			map[string]interface{}{"network_id": "net_012345", "wg_peer_id": "wgp_0123456789ab"}},
		{"slide_recovery", "delete_ipsec", "/v1/network/net_012345/ipsec/ipsec_0123456789ab",
			map[string]interface{}{"network_id": "net_012345", "ipsec_id": "ipsec_0123456789ab"}},
		{"slide_recovery", "delete_vm", "/v1/restore/virt/virt_0123456789ab",
			map[string]interface{}{"virt_id": "virt_0123456789ab"}},
		{"slide_files", "delete_restore", "/v1/restore/file/fr_0123456789ab",
			map[string]interface{}{"file_restore_id": "fr_0123456789ab"}},
		{"slide_clients", "delete", "/v1/client/c_0123456789ab",
			map[string]interface{}{"client_id": "c_0123456789ab"}},
	}
	for _, tc := range cases {
		args := map[string]interface{}{"operation": tc.op}
		for k, v := range tc.args {
			args[k] = v
		}
		out, err := toolRegistry[tc.tool](args)
		if err != nil {
			t.Fatalf("%s/%s: %v", tc.tool, tc.op, err)
		}
		var body map[string]interface{}
		if err := json.Unmarshal([]byte(out), &body); err != nil {
			t.Fatalf("%s/%s returned non-JSON %q", tc.tool, tc.op, out)
		}
		if body["deleted"] != true {
			t.Errorf("%s/%s: deleted != true: %v", tc.tool, tc.op, body)
		}
		for k, v := range tc.args {
			if body[k] != v {
				t.Errorf("%s/%s: %s=%v, want %v", tc.tool, tc.op, k, body[k], v)
			}
		}
		reqs := requests()
		last := reqs[len(reqs)-1]
		if last.Method != http.MethodDelete || last.Path != tc.path {
			t.Errorf("%s/%s sent %s %s, want DELETE %s", tc.tool, tc.op, last.Method, last.Path, tc.path)
		}
	}
}

func TestWGPeerWriteSurvivesFailedNetworkRead(t *testing.T) {
	const peer = `{"wg_peer_id":"wgp_0123456789ab","peer_name":"laptop","wg_public_key":"pub","wg_private_key":"ONE-TIME-PRIVATE",` +
		`"wg_address":"192.168.178.2/32","wg_endpoint":"203.0.113.1:51820","remote_networks":["10.0.0.0/24"]}`
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/network/net_012345/wg-peer",
			r.Method == http.MethodPatch && r.URL.Path == "/v1/network/net_012345/wg-peer/wgp_0123456789ab":
			writeJSON(w, http.StatusOK, peer)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/network/net_012345":
			writeJSON(w, http.StatusForbidden, apiErrorBody("err_insufficient_permissions", "network:read"))
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsSafe)
	useTestHTTPServer(t, srv)

	for _, args := range []map[string]interface{}{
		{"operation": "create_wg_peer", "network_id": "net_012345", "peer_name": "laptop"},
		{"operation": "update_wg_peer", "network_id": "net_012345", "wg_peer_id": "wgp_0123456789ab", "peer_name": "laptop"},
	} {
		op := args["operation"].(string)
		out, err := handleRecoveryTool(args)
		if err != nil {
			t.Fatalf("%s returned an error after a successful write: %v", op, err)
		}
		var body map[string]interface{}
		if err := json.Unmarshal([]byte(out), &body); err != nil {
			t.Fatalf("%s: non-JSON %q", op, out)
		}
		if body["wg_private_key"] != "ONE-TIME-PRIVATE" || body["wg_peer_id"] != "wgp_0123456789ab" {
			t.Errorf("%s lost the peer: %v", op, body)
		}
		warning, _ := body["warning"].(string)
		if !strings.Contains(warning, "Do not retry") {
			t.Errorf("%s: missing retry warning: %v", op, body)
		}
		if _, ok := body["_wireguard_config"]; ok {
			t.Errorf("%s: _wireguard_config built without the server key", op)
		}
	}
	posts := 0
	for _, r := range requests() {
		if r.Method == http.MethodPost {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("create_wg_peer POSTed %d times, want 1", posts)
	}
}

func TestUpdateNetworkRejectsBridgeDeviceChange(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		writeJSON(w, http.StatusOK, `{}`)
	})
	setupTestEnv(t, ToolsSafe)
	useTestHTTPServer(t, srv)
	_, err := handleRecoveryTool(map[string]interface{}{
		"operation": "update_network", "network_id": "net_012345", "bridge_device_id": "d_0123456789ab",
	})
	if err == nil || !strings.Contains(err.Error(), "bridge_device_id cannot be changed") {
		t.Fatalf("expected a bridge_device_id error, got %v", err)
	}
	if n := len(requests()); n != 0 {
		t.Errorf("sent %d requests before rejecting", n)
	}
}

func TestResponseShapingAppliesFieldsFormatHints(t *testing.T) {
	legacy := func(map[string]interface{}) (string, error) {
		return "{\n  \"data\": [{\"virt_id\": \"virt_0123456789ab\", \"state\": \"running\", \"vnc_password\": \"x\"}],\n  \"pagination\": {}\n}", nil
	}
	shaped := withResponseShaping(legacy)

	out, err := shaped(map[string]interface{}{"_tool": "slide_recovery", "operation": "boot_vm", "fields": "virt_id,state", "format": "compact"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\n") || strings.Contains(out, "vnc_password") || !strings.Contains(out, `"virt_id":"virt_0123456789ab"`) {
		t.Errorf("fields/compact not applied: %s", out)
	}
	if !strings.Contains(out, "next_steps") {
		t.Errorf("next_steps not attached for slide_recovery boot_vm: %s", out)
	}

	out, _ = shaped(map[string]interface{}{"_tool": "slide_recovery", "operation": "boot_vm", "hints": "off"})
	if strings.Contains(out, "next_steps") || !strings.Contains(out, "\n  ") {
		t.Errorf("hints=off / default layout not honoured: %s", out)
	}

	out, _ = shaped(map[string]interface{}{"_tool": "slide_recovery", "operation": "boot_vm", "format": "detailed"})
	if !strings.Contains(out, "\n  ") || !strings.Contains(out, "next_steps") {
		t.Errorf("detailed output should stay indented with hints: %s", out)
	}
}
