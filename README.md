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


## OS Process Sandboxing

Shell commands launched by `exec_command` are confined by an OS-level process sandbox whenever the host provides one, matching upstream Codex's sandbox modes:

- **macOS (`darwin`)**: `/usr/bin/sandbox-exec` (Seatbelt) using upstream's `.sbpl` policies. `read-only` denies all filesystem writes (except `/dev/null` and PTYs) and disables network access; `workspace-write` allows writes only inside the workspace root and system temp directories (`/private/tmp`, `/private/var/tmp`, `$TMPDIR`) while protecting `.git`, `.agents`, `.codex`, and `.aws` from modification and disabling network access by default; `danger-full-access` runs unsandboxed.
- **Linux**: `bwrap` (bubblewrap) when on `PATH` (`--ro-bind / /`, `--dev /dev`, `--proc /proc`, `--unshare-user --unshare-pid --unshare-ipc --cap-drop ALL`, `--unshare-net` by default, with `--bind` on the workspace root + temp dirs and `--ro-bind` overlays on `.git`/`.agents`/`.codex`/`.aws` under `workspace-write`).
- **Windows & Linux without `bwrap`**: no OS process sandbox is available, so `pig-codex` fails closed for shell commands — non-read-only commands prompt for approval under `on-request`/`on-failure` and are denied under `never` (unless `danger-full-access`), and the header and `/status` explicitly display `workspace-write (no OS sandbox: commands ask first)` rather than the bare mode name. `apply_patch` always enforces workspace containment and `read-only` rejection in-process on every OS.
## Tern

When run directly in a [Tern](https://stencil.so/tern) pane (`TERM_PROGRAM=tern` with no multiplexer such as `TMUX`, `STY`, `ZELLIJ`, or `HERDR_ENV` in between and Tern's "Native program surfaces" enabled), `pig-codex` draws natively through the Tern Surface Protocol (TSP) via `pig-tern/frontend`. Outside Tern, or if Tern does not answer the hello / closes the surface mid-run, it falls back seamlessly to `pig-codex`'s ANSI TUI.

- **Native elements**: branded `>_ pig-codex` welcome card (`card`), structured assistant turns (`col`/`md` with `text` turn footer), toasts (`toast`) and compaction dividers (`rule`), numbered approval overlays (`card`/`button`) and inline forms, tool cards (`shell` for `exec_command`/`shell_command` with `Ran`/`Running` titles, `diff` for `apply_patch` with per-file `+N -M` stats, `checklist` for `update_plan`, `agent` for subagents, `tool` for `view_image`/`write_stdin`/MCP/etc.), consecutive read/search/list exploration commands folded into an `Explored` tool group, right-docked status sidebar (`overlay` with `kv`, `meter` for context left, live collapsible `checklist` for the active plan toggled by `Ctrl+P`, warnings list toggled by `F2`, and `table` for background processes; machine-readable `codex-state:` JSON is stripped from the bottom status strip via `FooterFilter`), composer-top dock header for Plan mode (`col`/`row`/`badge`, toggled by `Shift+Tab`), native `editor` with caret-anchored autocomplete, `picker`/`prefs` sheets for selectors and settings, custom working row with Stop (`row`/`spinner`/`elapsed`/`button`), and post-turn receipt (`text`).
- **Opt-outs**: set `PIG_TUI_NATIVE=0` (or `TERN_TSP=0`) to stay on `pig-codex`'s ANSI TUI inside Tern; set `PIG_CODEX_STOCK_TUI=1` to decline both native Tern and ANSI and use PiG's stock TUI.

## Verification
Verified with `pig-porter` v3.1 (`0 P0, 0 P1, 0 P2` static audit, 100% portmap parity, drop-in + E2E + live PTY frame invariants). See [`piglets/pig-codex/PARITY.md`](piglets/pig-codex/PARITY.md).
