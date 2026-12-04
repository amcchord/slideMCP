package main

// Tests for stdout hygiene (#1), the slide.recipes egress opt-in (#4) and
// secret redaction (#18).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

const (
	testVMPassword  = "vnc-Secret-0001"
	testWGPrivate   = "wgPrivKeySecret000000000000000000000000000="
	testIPSecPSK    = "ipsec-psk-Secret-0001"
	testSharePasswd = "smb-share-Secret-0001"
)

var testVMJSON = `{"virt_id":"virt_0123456789ab","device_id":"d_0123456789ab","agent_id":"a_0123456789ab",
"snapshot_id":"s_0123456789ab","state":"running","created_at":"2026-01-01T00:00:00Z","cpu_count":2,
"memory_in_mb":4096,"disk_bus":"virtio","network_model":"virtio","rdp_endpoint":"203.0.113.7:3389",
"vnc":[{"type":"cloud","websocket_uri":"wss://vnc.example.test/ws/1"}],"vnc_password":"` + testVMPassword + `"}`

var testNetworkJSON = `{"network_id":"net_012345","type":"standard","name":"DR","comments":"","bridge_device_id":"",
"router_prefix":"10.0.0.1/24","dhcp":true,"dhcp_range_start":"10.0.0.10","dhcp_range_end":"10.0.0.99",
"nameservers":[],"internet":true,"connected_virt_ids":[],
"ipsec_conns":[{"ipsec_id":"ipsec_0123456789ab","name":"hq","psk":"` + testIPSecPSK + `","local_id":"l","local_addrs":[],"local_networks":[],"remote_id":"r","remote_addrs":["198.51.100.1"],"remote_networks":["192.168.0.0/24"]}],
"port_forwards":[],"wg":true,"wg_prefix":"10.1.0.1/24","wg_public_key":"serverPub=",
"wg_peers":[{"wg_peer_id":"wgp_0123456789ab","peer_name":"laptop","wg_public_key":"peerPub=","wg_private_key":"` + testWGPrivate + `","wg_address":"10.1.0.2/32","wg_endpoint":"203.0.113.9:51820","remote_networks":[]}]}`

// captureStdout runs fn with os.Stdout redirected and returns what was written.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stdout = old }()
	fn()
	os.Stdout = old
	w.Close()
	return <-done
}

// #1: stdout is the stdio JSON-RPC stream; no handler may write to it, even
// when the optional slide.recipes upload fails.
func TestHandlersNeverWriteToStdout(t *testing.T) {
	f := newFakeSlide(t, ToolsFull)
	f.json("GET", "/v1/restore/virt/virt_0123456789ab", 200, testVMJSON)
	f.json("GET", "/v1/restore/virt", 200, `{"data":[`+testVMJSON+`],"pagination":{}}`)
	f.json("GET", "/v1/network", 200, `{"data":[`+testNetworkJSON+`],"pagination":{}}`)
	f.json("GET", "/v1/network/net_012345", 200, testNetworkJSON)
	f.json("GET", "/v1/device", 200, `{"data":[],"pagination":{}}`)
	f.external = func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("slide.recipes unreachable")
	}

	calls := []map[string]interface{}{
		{"operation": "get_rdp_bookmark", "virt_id": "virt_0123456789ab"},
		{"operation": "list_vms"},
		{"operation": "get_vm", "virt_id": "virt_0123456789ab", "include_secrets": true},
		{"operation": "list_networks"},
		{"operation": "get_network", "network_id": "net_012345"},
		{"operation": "get_vm", "virt_id": "../../etc"}, // rejected by validation
	}
	for _, helpers := range []bool{false, true} {
		config.ExternalHelpers = helpers
		out := captureStdout(t, func() {
			for _, args := range calls {
				_, _ = handleRecoveryTool(args)
			}
			_, _ = handleDevicesTool(map[string]interface{}{"operation": "list"})
			_, _ = handleHelpTool(map[string]interface{}{"operation": "getting_started"})
		})
		if out != "" {
			t.Fatalf("external_helpers=%v: handlers wrote %d bytes to stdout: %q", helpers, len(out), out)
		}
	}
	if !f.sawHost("slide.recipes") {
		t.Fatal("expected the opted-in RDP upload to be attempted (and fail) in this test")
	}
}

// #4: by default nothing leaves for slide.recipes; the .rdp content is
// returned inline and no VNC viewer link is generated.
func TestNoSlideRecipesEgressByDefault(t *testing.T) {
	f := newFakeSlide(t, ToolsReadOnly)
	f.json("GET", "/v1/restore/virt/virt_0123456789ab", 200, testVMJSON)
	f.json("GET", "/v1/restore/virt", 200, `{"data":[`+testVMJSON+`],"pagination":{}}`)

	var outputs []string
	for _, args := range []map[string]interface{}{
		{"operation": "get_rdp_bookmark", "virt_id": "virt_0123456789ab"},
		{"operation": "get_vm", "virt_id": "virt_0123456789ab", "include_secrets": true},
		{"operation": "list_vms", "include_secrets": true},
	} {
		out, err := handleRecoveryTool(args)
		if err != nil {
			t.Fatalf("%v: %v", args["operation"], err)
		}
		outputs = append(outputs, out)
	}
	if f.sawHost("slide.recipes") {
		t.Fatal("a request was sent to slide.recipes without --external-helpers")
	}
	joined := strings.Join(outputs, "\n")
	for _, banned := range []string{"slide.recipes", "_vnc_viewer_url", "vnc_viewer_url", "download_url"} {
		if strings.Contains(joined, banned) {
			t.Errorf("default output mentions %q", banned)
		}
	}
	var rdp map[string]interface{}
	if err := json.Unmarshal([]byte(outputs[0]), &rdp); err != nil {
		t.Fatal(err)
	}
	if content, _ := rdp["content"].(string); !strings.Contains(content, "full address:s:203.0.113.7:3389") {
		t.Errorf("RDP content should be inline, got %v", rdp["content"])
	}
}

// #4 opt-in: --external-helpers uploads the .rdp and, with include_secrets,
// adds the VNC viewer link; without include_secrets there is still no link.
func TestExternalHelpersOptIn(t *testing.T) {
	f := newFakeSlide(t, ToolsSafe)
	config.ExternalHelpers = true
	f.json("GET", "/v1/restore/virt/virt_0123456789ab", 200, testVMJSON)
	var uploads []string
	f.external = func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		uploads = append(uploads, r.Method+" "+r.URL.String()+" "+string(body))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"rdpID":"abc123"}`)), Header: http.Header{}}, nil
	}

	out, err := handleRecoveryTool(map[string]interface{}{"operation": "get_rdp_bookmark", "virt_id": "virt_0123456789ab"})
	if err != nil {
		t.Fatal(err)
	}
	if len(uploads) != 1 || !strings.HasPrefix(uploads[0], "POST https://www.slide.recipes/") {
		t.Fatalf("expected one upload to slide.recipes, got %v", uploads)
	}
	if !strings.Contains(out, "rdpID=abc123") || !strings.Contains(out, "Third-party link") {
		t.Errorf("opt-in RDP result should carry the labelled download link: %s", out)
	}

	out, err = handleRecoveryTool(map[string]interface{}{"operation": "get_vm", "virt_id": "virt_0123456789ab"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "_vnc_viewer_url") || strings.Contains(out, testVMPassword) {
		t.Errorf("without include_secrets the VNC link/password must be absent: %s", out)
	}
	out, err = handleRecoveryTool(map[string]interface{}{"operation": "get_vm", "virt_id": "virt_0123456789ab", "include_secrets": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "_vnc_viewer_url") || !strings.Contains(out, "https://slide.recipes/mcpTools/vncViewer.php?") {
		t.Errorf("include_secrets + external helpers should add the viewer link: %s", out)
	}
}

// #18: secrets are redacted unless include_secrets=true.
func TestSecretsRedactedByDefault(t *testing.T) {
	f := newFakeSlide(t, ToolsReadOnly)
	f.json("GET", "/v1/restore/virt/virt_0123456789ab", 200, testVMJSON)
	f.json("GET", "/v1/restore/virt", 200, `{"data":[`+testVMJSON+`],"pagination":{}}`)
	f.json("GET", "/v1/network", 200, `{"data":[`+testNetworkJSON+`],"pagination":{}}`)
	f.json("GET", "/v1/network/net_012345", 200, testNetworkJSON)
	image := `{"image_export_id":"ie_0123456789ab","device_id":"d_0123456789ab","agent_id":"a_0123456789ab","snapshot_id":"s_0123456789ab","image_type":"vhdx","created_at":"2026-01-01T00:00:00Z","password":"` + testSharePasswd + `"}`
	f.json("GET", "/v1/restore/image", 200, `{"data":[`+image+`],"pagination":{}}`)
	f.json("GET", "/v1/restore/image/ie_0123456789ab", 200, image)

	secrets := []string{testVMPassword, testWGPrivate, testIPSecPSK, testSharePasswd}
	calls := []map[string]interface{}{
		{"operation": "list_vms"},
		{"operation": "get_vm", "virt_id": "virt_0123456789ab"},
		{"operation": "list_networks"},
		{"operation": "get_network", "network_id": "net_012345"},
		{"operation": "list_images"},
		{"operation": "get_image", "image_export_id": "ie_0123456789ab"},
	}
	var redacted, revealed strings.Builder
	for _, args := range calls {
		out, err := handleRecoveryTool(args)
		if err != nil {
			t.Fatalf("%v: %v", args["operation"], err)
		}
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("%v leaked a secret by default", args["operation"])
			}
		}
		if !strings.Contains(out, "include_secrets=true") {
			t.Errorf("%v should say how to reveal the redacted secret", args["operation"])
		}
		redacted.WriteString(out)

		withSecrets := map[string]interface{}{"include_secrets": true}
		for k, v := range args {
			withSecrets[k] = v
		}
		out, err = handleRecoveryTool(withSecrets)
		if err != nil {
			t.Fatal(err)
		}
		revealed.WriteString(out)
	}
	if strings.Contains(redacted.String(), "PrivateKey = "+testWGPrivate) {
		t.Error("_wireguard_config leaked the private key")
	}
	for _, s := range secrets {
		if !strings.Contains(revealed.String(), s) {
			t.Errorf("include_secrets=true should return %q", s)
		}
	}
}

// create_wg_peer exists to hand over the new peer's private key.
func TestCreateWGPeerStillReturnsPrivateKey(t *testing.T) {
	f := newFakeSlide(t, ToolsSafe)
	f.json("POST", "/v1/network/net_012345/wg-peer", 201, `{"wg_peer_id":"wgp_0123456789ab","peer_name":"laptop","wg_public_key":"peerPub=","wg_private_key":"`+testWGPrivate+`","wg_address":"10.1.0.2/32","wg_endpoint":"203.0.113.9:51820","remote_networks":[]}`)
	f.json("GET", "/v1/network/net_012345", 200, testNetworkJSON)
	out, err := handleRecoveryTool(map[string]interface{}{"operation": "create_wg_peer", "network_id": "net_012345", "peer_name": "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, testWGPrivate) {
		t.Errorf("create_wg_peer must return the one-time private key: %s", out)
	}
}
