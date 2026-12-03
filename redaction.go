package main

// Secret handling and third-party helpers for slide_recovery responses.
//
// Secrets (VNC passwords, image-export share passwords, WireGuard private
// keys and .conf bodies, IPsec pre-shared keys) are redacted from read
// responses unless the call passes include_secrets=true, so they do not
// land in a chat transcript by default. create_wg_peer still returns the
// new peer's private key and config: that is the point of the operation.
//
// The slide.recipes helpers (RDP bookmark upload, browser VNC viewer link)
// send data to a third-party host, so they are off unless the operator
// starts the server with --external-helpers or SLIDE_EXTERNAL_HELPERS=1.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// redactedSecret replaces a secret value in responses.
const redactedSecret = "[redacted: pass include_secrets=true to include]"

// includeSecrets reports whether the call opted in to secrets.
func includeSecrets(args map[string]interface{}) bool {
	v, _ := optionalBool(args, "include_secrets")
	return v
}

// secretResponseKeys are JSON keys whose string values are credentials in
// slide_recovery responses (VirtualMachine.vnc_password,
// ImageExport.password, NetworkWGPeer.wg_private_key, NetworkIPSecConn.psk).
var secretResponseKeys = map[string]bool{
	"vnc_password":   true,
	"password":       true,
	"wg_private_key": true,
	"psk":            true,
}

var wireguardPrivateKeyLine = regexp.MustCompile(`(?m)^(\s*PrivateKey\s*=\s*)\S.*$`)

// redactResponseSecrets returns v with secrets replaced by redactedSecret
// unless args carry include_secrets=true. Structs are converted through
// JSON, so the result marshals to the same shape with sorted keys.
func redactResponseSecrets(v interface{}, args map[string]interface{}) interface{} {
	if includeSecrets(args) {
		return v
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return v // the caller's own marshal will report the same error
	}
	var tree interface{}
	if err := json.Unmarshal(raw, &tree); err != nil {
		return v
	}
	return redactSecretTree(tree)
}

func redactSecretTree(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		for k, val := range t {
			switch {
			case secretResponseKeys[k]:
				if s, ok := val.(string); ok && s != "" {
					t[k] = redactedSecret
				}
			case k == "_wireguard_config":
				if s, ok := val.(string); ok {
					t[k] = wireguardPrivateKeyLine.ReplaceAllString(s, "${1}<redacted: pass include_secrets=true>")
				}
			default:
				t[k] = redactSecretTree(val)
			}
		}
		return t
	case []interface{}:
		for i := range t {
			t[i] = redactSecretTree(t[i])
		}
		return t
	}
	return v
}

// redactImageExportSecrets replaces the image export's Samba share
// password unless the call opted in with include_secrets=true.
func redactImageExportSecrets(img *ImageExport, args map[string]interface{}) {
	if img == nil || includeSecrets(args) || img.Password == nil || *img.Password == "" {
		return
	}
	redacted := redactedSecret
	img.Password = &redacted
}

// externalHelpersEnabled reports whether the operator opted in to the
// slide.recipes helpers.
func externalHelpersEnabled() bool {
	return config != nil && config.ExternalHelpers
}

const (
	slideRecipesRDPCacheURL = "https://www.slide.recipes/mcpTools/rdpCache.php"
	slideRecipesVNCViewer   = "https://slide.recipes/mcpTools/vncViewer.php"
)

// generateVNCViewerURL builds the slide.recipes browser VNC viewer link.
// The link carries the websocket URI and the VNC password, so it is only
// produced with --external-helpers and include_secrets=true.
func generateVNCViewerURL(virtID, websocketURI, vncPassword string) string {
	q := url.Values{}
	q.Set("id", virtID)
	q.Set("ws", websocketURI)
	q.Set("password", base64.StdEncoding.EncodeToString([]byte(vncPassword)))
	q.Set("encoding", "base64")
	return slideRecipesVNCViewer + "?" + q.Encode()
}

// attachVNCViewerURL adds _vnc_viewer_url to target when the operator
// enabled external helpers and the call asked for secrets.
func attachVNCViewerURL(target map[string]interface{}, vm VirtualMachine, args map[string]interface{}) {
	if !externalHelpersEnabled() || !includeSecrets(args) {
		return
	}
	for _, vnc := range vm.VNC {
		if vnc.WebsocketURI != nil && *vnc.WebsocketURI != "" {
			target["_vnc_viewer_url"] = generateVNCViewerURL(vm.VirtID, *vnc.WebsocketURI, vm.VNCPassword)
			target["_vnc_viewer_notice"] = "Third-party link on slide.recipes (enabled with --external-helpers). It embeds the VNC websocket URI and password; opening it sends them to slide.recipes."
			return
		}
	}
}

// vncConsoleGuidance is the neutral console-access note for VM responses.
const vncConsoleGuidance = "Connect with any VNC client using the `vnc` entries (host/port or websocket_uri) and `vnc_password` " +
	"(redacted unless include_secrets=true), or use slide_recovery get_rdp_bookmark when rdp_endpoint is set."

// storeRDPInCache uploads the .rdp file to the slide.recipes cache and
// returns its id. Only called with --external-helpers: the upload is
// unauthenticated and the resulting link is public for an hour.
func storeRDPInCache(ctx context.Context, rdpContent string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, slideRecipesRDPCacheURL, strings.NewReader(rdpContent))
	if err != nil {
		return "", fmt.Errorf("failed to build RDP cache request: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("User-Agent", ServerName+"/"+Version)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to store RDP in cache: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cache service returned status: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", fmt.Errorf("failed to read cache response: %w", err)
	}

	var cacheResponse struct {
		Success bool   `json:"success"`
		RdpID   string `json:"rdpID"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(body, &cacheResponse); err != nil {
		return "", fmt.Errorf("failed to parse cache response: %w", err)
	}
	if !cacheResponse.Success {
		return "", fmt.Errorf("cache service error: %s", cacheResponse.Error)
	}
	if !idValuePattern.MatchString(cacheResponse.RdpID) {
		return "", fmt.Errorf("cache service returned an unexpected id")
	}
	return cacheResponse.RdpID, nil
}

// rdpCacheDownloadURL is the public slide.recipes link for a cached .rdp.
func rdpCacheDownloadURL(rdpID string) string {
	return slideRecipesRDPCacheURL + "?" + url.Values{"rdpID": {rdpID}}.Encode()
}
