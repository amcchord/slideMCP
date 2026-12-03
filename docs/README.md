# Slide MCP Documentation

The primary project documentation is the root [README.md](../README.md);
AI coding assistants should start with [AGENTS.md](../AGENTS.md).

## Files

- **[SIGNING.md](SIGNING.md)** - macOS signing, notarization, and `.mcpb`
  release pipeline. Required reading before touching release tooling.
- **[CODE_SIGNING.md](CODE_SIGNING.md)** - Redirect to SIGNING.md.
- **[MODERNIZATION_NOTES.md](MODERNIZATION_NOTES.md)** - Per-release migration
  write-ups.
- **[openapi.json](openapi.json)** - Cached Slide API spec. Refresh from
  `https://api.slide.tech/openapi.json` when bumping the tracked API version.
- **[help/](help/)** - Markdown served by `slide_help` and the `slide://`
  resources (embedded into the binary at build time).
- **[progress/](progress/)** - Current state and session journal for agents.
