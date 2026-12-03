package main

import "testing"

// #25: the .mcpb tools_mode field is free text; casing and whitespace must
// not stop the extension from starting. The API key is trimmed.
func TestToolsModeAndAPIKeyNormalisation(t *testing.T) {
	for in, want := range map[string]string{
		" Safe ": ToolsSafe, "READ-ONLY": ToolsReadOnly, "Full\n": ToolsFull, " reporting": ToolsReadOnly, "": ToolsSafe, "  ": ToolsSafe,
	} {
		c := NewServerConfig()
		c.ToolsMode = in
		if err := c.ValidateToolsMode(); err != nil || c.ToolsMode != want {
			t.Errorf("ValidateToolsMode(%q) = %q, %v; want %q", in, c.ToolsMode, err, want)
		}
	}
	c := NewServerConfig()
	c.ToolsMode = "everything"
	if err := c.ValidateToolsMode(); err == nil {
		t.Error("unknown tools mode should still be rejected")
	}

	if got := resolveAPIKey("  tk_flag\n", "tk_env"); got != "tk_flag" {
		t.Errorf("flag key = %q", got)
	}
	if got := resolveAPIKey("", "tk_env\r\n"); got != "tk_env" {
		t.Errorf("env key = %q", got)
	}
	if got := resolveAPIKey("   ", " tk_env "); got != "tk_env" {
		t.Errorf("blank flag should fall back to env, got %q", got)
	}
	for v, want := range map[string]bool{"1": true, "true": true, " YES ": true, "on": true, "0": false, "": false, "no": false} {
		if got := envFlagEnabled(v); got != want {
			t.Errorf("envFlagEnabled(%q) = %v", v, got)
		}
	}
}
