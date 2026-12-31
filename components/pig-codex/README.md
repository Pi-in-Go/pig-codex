# pig-codex

Pure-Go OpenAI Codex CLI (`rust-v0.180.0` / `cfbdbdcc`) extension for PiG 1.0.0 (`github.com/Pi-in-Go/PiG/extensions/sdk v0.9.6`).

## Features

- **Read-only drop-in configuration**: Loads `~/.codex/config.toml` and `.codex/config.toml` (including profiles, MCP server declarations, `tui.statusline`, and `AGENTS.md` discovery) with Pig-wins precedence. Never mutates `~/.codex/config.toml`; Pig-owned overrides are saved atomically with symlink and mode preservation.
- **V4A `apply_patch`**: Full pure-Go implementation of Codex's V4A patch format (`*** Begin Patch`, `*** Add File:`, `*** Delete File:`, `*** Update File:`, `*** Move to:`, `@@` context hunks, `*** End of File`, `*** End Patch`) with workspace containment, sandbox enforcement, and permission/symlink preservation.
- **Approval & sandbox policy**: Evaluates `untrusted`, `on-failure`, `on-request`, and `never` approval policies alongside `read-only`, `workspace-write`, and `danger-full-access` sandbox modes, with dangerous-command detection and `EventToolCall` enforcement.
- **Canonical tools**: `shell_command`, `apply_patch`, `update_plan`, `view_image`, and `request_user_input`.
- **Slash commands**: `/status`, `/diff`, `/plan`, `/approvals`, `/sandbox`, `/model`, `/effort`, `/statusline`, `/debug-config`, `/help`.
- **Live frontend status protocol**: Publishes `CodexState` snapshots via `ctx.SetStatus("codex", "codex-state:"+json)` in TUI mode (unless `PIG_CODEX_STOCK_TUI=1`).
