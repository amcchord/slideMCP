package main

// "Setup needed" mode: the MCP server runs without a Slide API token
// instead of crashing. A host that launches slide-mcp-server before the
// user has pasted a token (or a hand-edited config that forgot the env
// var) then shows a working server: tools/list, prompts and the help
// resources work, slide_help explains how to connect, and every other tool
// call answers with notConnectedMessage instead of an opaque failure.

import "strings"

// slideConnected reports whether a Slide API token is configured.
func slideConnected() bool {
	return apiKey != ""
}

// notConnectedMessage is the answer to any Slide tool call (or API-backed
// resource read) while no token is configured. Written for the end user:
// the model is expected to relay it more or less verbatim.
func notConnectedMessage() string {
	return strings.TrimSpace(`
Slide isn't connected yet: no Slide API token has been set up for this app.

To connect:
1. Get a token: sign in at https://console.slide.tech, open My Settings -> API Tokens, and create one.
2. Claude Desktop: open Settings -> Extensions -> Slide Backup -> Configure, paste the token, save, then turn the extension off and on again.
3. Any other app (Claude Code, Codex, Cursor, VS Code, Windsurf): in a terminal, run ` + "`slide-mcp-server setup`" + ` and follow the prompts, or set SLIDE_API_KEY to the token in this app's MCP server settings. Then restart the app.

slide_help still works here (for example slide_help operation=getting_started).`)
}

// setupNeededMarkdown is prepended to slide_help getting_started and the
// slide://welcome resource while no token is configured.
func setupNeededMarkdown() string {
	return "## Slide isn't connected yet\n\n" +
		"Only slide_help works until a Slide API token is configured; every other Slide tool answers with these steps. " +
		"Walk the user through them first.\n\n" +
		strings.TrimSpace(strings.TrimPrefix(notConnectedMessage(), "Slide isn't connected yet: no Slide API token has been set up for this app.")) +
		"\n\n---\n\n"
}

// setupNeededInstructions is appended to the server instructions while no
// token is configured, so the model knows why tools fail before it calls one.
func setupNeededInstructions() string {
	return "\n\nNOT CONNECTED YET: no Slide API token is configured, so every tool except slide_help answers with connection steps instead of data. " +
		"If the user asks about Slide, explain how to connect (slide_help operation=getting_started has the steps): " +
		"create a token in Slide Console -> My Settings -> API Tokens; in Claude Desktop paste it in Settings -> Extensions -> Slide Backup; " +
		"in other apps run `slide-mcp-server setup` in a terminal or set SLIDE_API_KEY."
}

// resourceNeedsToken reports whether reading uri calls the Slide API.
func resourceNeedsToken(uri string) bool {
	switch uri {
	case resourceURIWelcome, resourceURIHelpGlossary, resourceURIHelpTroubleshoot, resourceURIDocsOpenAPI:
		return false
	}
	return true
}
