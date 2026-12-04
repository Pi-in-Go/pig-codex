# `pig-codex`

Unofficial Go port of [OpenAI Codex CLI](https://github.com/openai/codex) (`b5f14a17b3`, Apache-2.0) as a single fused [PiG](https://github.com/MichaelKinsy/PiG) v0.9.0 Piglet binary with a native D91 Codex TUI frontend.

> Unofficial and not affiliated with OpenAI.

## Features
- **Codex V4A `apply_patch`** (`Add`/`Update`/`Move`/`Delete`, 4-pass `seekSequence`, workspace containment, `read-only` sandbox rejection, symlink & mode preservation).
- **Read-only `~/.codex/config.toml` + `.codex/config.toml` drop-in** (pure-Go TOML parser, Pig-wins precedence, never mutates `CODEX_HOME`).
- **Approval & Sandbox Policies** (`untrusted`/`on-failure`/`on-request`/`never` × `read-only`/`workspace-write`/`danger-full-access`) + dangerous-command detection.
- **Canonical Codex Tools**: `shell_command` (bounded timeout, 256 KiB cap, Unix pgid kill), `apply_patch`, `update_plan`, `view_image`, `request_user_input`.
- **Slash Commands**: `/status`, `/diff`, `/plan`, `/approvals`, `/sandbox`, `/model`, `/effort`, `/statusline`, `/debug-config`, `/help`.
- **Native D91 Codex TUI**: `>_ OpenAI Codex` header card, rounded composer box, live collapsible Plan checklist, Codex statusline, windowed `Selector`/`Settings` with `Confirm`, Kitty keyboard protocol, `NO_COLOR`, and `SIGWINCH` overlay retention.

## Verification
Verified with `pig-porter` v3.1 (`0 P0, 0 P1, 0 P2` static audit, 100% portmap parity, drop-in + E2E + live PTY frame invariants). See [`piglets/pig-codex/PARITY.md`](piglets/pig-codex/PARITY.md).
