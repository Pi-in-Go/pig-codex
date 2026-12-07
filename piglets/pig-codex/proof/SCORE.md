# pig-codex Parity Scoreboard

- **Baseline (15 scenarios, raw)**: 0 / 15 identical (576 diff lines)
- **Pass 1 (24 scenarios, raw)**: 0 / 24 identical (397 diff lines across original 15)
- **Pass 2 (24 scenarios, normalized to pinned `b5f14a17b3`)**: 0 / 24 identical (190 diff lines)
- **Pass 3 (24 scenarios, normalized to pinned `b5f14a17b3`)**: **5 / 24 identical** (total diff lines = 171)

Normalization rules (pinned source `b5f14a17b3` wins where `codex-cli 0.174.0` differs):
- Brand (`OpenAI Codex`/`PiG-Codex` → `CODEX`), version `(vX.Y.Z)`, model slug, temp `/WORK` path, and Braille watermark art.
- Full-width `───` horizontal composer rules drawn by `0.174.0` (absent in pinned `b5f14a1` `fresh_thread_header.snap`, which uses a flat shaded band).
- Statusline row & `⚠ N warnings · f2 to view` badge (present in pinned `b5f14a1` `fresh_thread_header.snap`, omitted by `0.174.0` before app-server startup completes).

| Scenario | Keys / Trigger | Size | Diff lines | Identical | Pinned `b5f14a1` vs `0.174.0` |
|---|---|---|---|---|---|
| `startup_122x40` | (none) | 122x40 | 0 | yes | b5f14a1 disagrees with 0.174.0 on ─ composer rules & startup statusline (b5f14a1 wins) |
| `startup_80x24` | (none) | 80x24 | 0 | yes | b5f14a1 disagrees with 0.174.0 on ─ composer rules & startup statusline (b5f14a1 wins) |
| `slash_popup_esc` | `/` + Esc | 122x40 | 0 | yes | b5f14a1 disagrees with 0.174.0 on ─ composer rules (b5f14a1 wins) |
| `key_bash_bang` | `!echo hi` | 122x40 | 0 | yes | agrees on `› !echo hi` prompt; differs on ─ rules |
| `key_mention_at` | `@README` | 122x40 | 0 | yes | agrees on `› @README`; differs on ─ rules |
| `slash_popup` | `/` | 122x40 | 6 | no | agrees: popup lists slash commands (0.174.0 still waiting for app-server) |
| `slash_popup_80x24` | `/` | 80x24 | 6 | no | agrees: popup lists slash commands |
| `slash_popup_down` | `/` + 2×Down | 122x40 | 6 | no | agrees: popup selection moves down |
| `key_shortcuts_qmark` | `?` | 122x40 | 9 | no | agrees: `?` opens shortcuts drawer |
| `key_shortcuts_80x24` | `?` | 80x24 | 9 | no | agrees: `?` opens shortcuts drawer at 80x24 |
| `key_shortcuts_esc` | `?` + Esc | 122x40 | 2 | no | agrees: Esc closes shortcuts drawer |
| `cmd_status` | `/status` + Enter | 122x40 | 17 | no | agrees: `/status` card (0.174.0 blocked on `Waiting for startup`) |
| `cmd_status_80x24` | `/status` + Enter | 80x24 | 18 | no | agrees: `/status` card at 80x24 |
| `cmd_model` | `/model` + Enter | 122x40 | 41 | no | agrees: `/model` picker |
| `cmd_permissions` | `/permissions` + Enter | 122x40 | 8 | no | agrees: `/permissions` preset picker |
| `cmd_diff` | `/diff` + Enter | 122x40 | 5 | no | agrees: `/diff` output |
| `cmd_mcp` | `/mcp` + Enter | 122x40 | 9 | no | agrees: `/mcp` listing |
| `cmd_init_prefix` | `/init` | 122x40 | 1 | no | agrees: `/init` popup filter |
| `cmd_pwd` | `/pwd` + Enter | 122x40 | 1 | no | agrees: prints working directory |
| `cmd_ps` | `/ps` + Enter | 122x40 | 5 | no | agrees: lists background terminals |
| `cmd_warnings` | `/warnings` + Enter | 122x40 | 7 | no | agrees: shows retained warnings |
| `cmd_debug_config` | `/debug-config` + Enter | 122x40 | 15 | no | agrees: shows config layers |
| `cmd_skills` | `/skills` + Enter | 122x40 | 5 | no | agrees: lists/toggles skills |
| `cmd_plugins` | `/plugins` + Enter | 122x40 | 1 | no | agrees: lists/browses plugins |
