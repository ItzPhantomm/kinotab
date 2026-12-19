# MCP Setup

KinoTab ships a built-in stdio JSON-RPC 2.0 MCP server with eight concise tools (`browser_open`, `browser_snapshot`, `browser_action`, `browser_screenshot`, `browser_burst`, `browser_audit`, `browser_diff`, `browser_close`).

## Generate Ready-to-Use Config

```bash
kinotab mcp init claude
kinotab mcp init cursor
kinotab mcp init gemini
kinotab mcp init codex
```

## Example `.mcp.json`

```json
{
  "mcpServers": {
    "kinotab": {
      "command": "/path/to/kinotab",
      "args": ["mcp"]
    }
  }
}
```

## Passing Engine Flags to MCP

Add flags before `mcp`:

```json
{
  "mcpServers": {
    "kinotab": {
      "command": "/path/to/kinotab",
      "args": ["--engine", "adb", "--viewport", "phone", "mcp"]
    }
  }
}
```

## Quick Smoke Test

```bash
echo '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' | kinotab mcp
```
