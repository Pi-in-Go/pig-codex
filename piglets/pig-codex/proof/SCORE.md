# pig-codex Parity Scoreboard

- **Baseline (15 scenarios, raw)**: 0 / 15 identical (576 diff lines)
- **Pass 1 (24 scenarios, raw)**: 0 / 24 identical (397 diff lines across original 15)
- **Pass 2 (24 scenarios, normalized to pinned `b5f14a17b3`)**: 0 / 24 identical (190 diff lines)
- **Pass 3 (24 scenarios, normalized to pinned `b5f14a17b3`)**: 5 / 24 identical (171 diff lines)
- **Pass 4 (38 scenarios, normalized to pinned `b5f14a17b3`)**: 11 / 38 identical (429 diff lines)
- **Pass 5 (47 scenarios, normalized to pinned `b5f14a17b3`)**: 15 / 47 identical (442 diff lines)
- **Pass 6 (53 scenarios: +6 live stub-provider approval & full-turn scenarios at 122x40 & 80x24)**: **15 / 53 identical** (total diff lines = 526)

Normalization rules (pinned source `b5f14a17b3` wins where `codex-cli 0.174.0` differs):
- Brand (`OpenAI Codex`/`PiG-Codex` → `CODEX`), version `(vX.Y.Z)`, model slug, temp `/WORK` path, and Braille watermark art.
- Full-width `───` horizontal composer rules & post-handshake startup tips block drawn by `0.174.0` (absent in pinned `b5f14a1` `fresh_thread_header.snap`).
- Statusline row, `← for agents` multi-session prefix, and `⚠ N warnings · f2 to view` badge.

| Scenario | Keys / Trigger | Size | Diff lines | Identical | Pinned `b5f14a1` vs `0.174.0` |
|---|---|---|---|---|---|
| `startup_122x40` | (none) | 122x40 | 0 | yes | b5f14a1 disagrees with 0.174.0 on ─ rules & tips block (b5f14a1 wins) |
| `startup_80x24` | (none) | 80x24 | 0 | yes | b5f14a1 disagrees with 0.174.0 on ─ rules & tips block (b5f14a1 wins) |
| `startup_100x30` | (none) | 100x30 | 0 | yes | b5f14a1 disagrees with 0.174.0 on ─ rules & tips block (b5f14a1 wins) |
| `slash_popup` | `/` | 122x40 | 5 | no | agrees: `› /cmd  desc` popup above composer |
| `slash_popup_80x24` | `/` | 80x24 | 13 | no | agrees: `› /cmd  desc` popup above composer at 80x24 |
| `slash_popup_100x30` | `/` | 100x30 | 5 | no | agrees: `› /cmd  desc` popup above composer at 100x30 |
| `slash_popup_down` | `/` + 2×Down | 122x40 | 13 | no | agrees: popup selection moves down |
| `slash_popup_esc` | `/` + Esc | 122x40 | 1 | no | agrees: Esc closes slash popup (upstream shows `tab to queue message` hint) |
| `key_shortcuts_qmark` | `?` | 122x40 | 23 | no | agrees: `?` opens shortcuts drawer |
| `key_shortcuts_80x24` | `?` | 80x24 | 23 | no | agrees: `?` opens shortcuts drawer at 80x24 |
| `key_shortcuts_esc` | `?` + Esc | 122x40 | 0 | yes | agrees: Esc closes shortcuts drawer |
| `key_bash_bang` | `!echo hi` | 122x40 | 2 | no | agrees: `! echo hi` prompt; differs on `tab to queue message` / `Shell mode` hint |
| `key_mention_at` | `@README` | 122x40 | 6 | no | agrees: `@` file search popup above composer |
| `key_skill_dollar` | `$` | 122x40 | 10 | no | agrees: `$` skill mention prefix |
| `cmd_status` | `/status` + Enter | 122x40 | 20 | no | agrees: `/status` card (0.174.0 uses tabbed modal vs b5f14a1 card) |
| `cmd_status_80x24` | `/status` + Enter | 80x24 | 21 | no | agrees: `/status` card at 80x24 |
| `cmd_model` | `/model` + Enter | 122x40 | 43 | no | agrees: `/model` picker |
| `cmd_model_down_esc` | `/model` + Down + Esc | 122x40 | 0 | yes | agrees: `/model` picker move + cancel |
| `cmd_permissions` | `/permissions` + Enter | 122x40 | 14 | no | agrees: Update Model Permissions picker |
| `cmd_permissions_100x30` | `/permissions` + Enter | 100x30 | 14 | no | agrees: Update Model Permissions picker at 100x30 |
| `cmd_permissions_down_esc` | `/permissions` + Down + Esc | 122x40 | 0 | yes | agrees: `/permissions` move + cancel |
| `cmd_diff` | `/diff` + Enter | 122x40 | 44 | no | agrees: `/diff` output |
| `cmd_mcp` | `/mcp` + Enter | 122x40 | 6 | no | agrees: `/mcp` listing |
| `cmd_init_prefix` | `/init` | 122x40 | 0 | yes | agrees: `› /init  create an AGENTS.md...` popup |
| `cmd_pwd` | `/pwd` + Enter | 122x40 | 0 | yes | agrees: `• Current working directory: /WORK` |
| `cmd_pwd_100x30` | `/pwd` + Enter | 100x30 | 0 | yes | agrees: `• Current working directory: /WORK` at 100x30 |
| `cmd_ps` | `/ps` + Enter | 122x40 | 6 | no | agrees: background terminals output |
| `cmd_warnings` | `/warnings` + Enter | 122x40 | 9 | no | agrees: warnings output |
| `cmd_debug_config` | `/debug-config` + Enter | 122x40 | 25 | no | agrees: config layers output |
| `cmd_skills` | `/skills` + Enter | 122x40 | 31 | no | agrees: skills output |
| `cmd_plugins` | `/plugins` + Enter | 122x40 | 22 | no | agrees: plugins output |
| `cmd_statusline` | `/statusline` + Enter | 122x40 | 16 | no | agrees: statusline output/picker |
| `cmd_theme` | `/theme` + Enter | 122x40 | 20 | no | agrees: theme picker |
| `cmd_theme_down_esc` | `/theme` + Down + Esc | 122x40 | 0 | yes | agrees: `/theme` picker move + cancel |
| `cmd_review` | `/review` + Enter | 122x40 | 13 | no | agrees: review target picker |
| `cmd_review_down_esc` | `/review` + Down + Esc | 122x40 | 0 | yes | agrees: `/review` picker move + cancel |
| `cmd_resume` | `/resume` + Enter | 122x40 | 16 | no | agrees: resume picker |
| `cmd_resume_down_esc` | `/resume` + Down + Esc | 122x40 | 0 | yes | agrees: `/resume` picker move + cancel |
| `cmd_plan_prefix` | `/plan` | 122x40 | 0 | yes | agrees: `› /plan  switch to Plan mode` popup |
| `cmd_rollout` | `/rollout` + Enter | 122x40 | 7 | no | agrees: rollout file path output |
| `cmd_stop` | `/stop` + Enter | 122x40 | 0 | yes | agrees: `• Stopping all background terminals.` |
| `cmd_cd_dot` | `/cd .` + Enter | 122x40 | 6 | no | agrees: `/cd .` directory change |
| `cmd_rename_prefix` | `/rename` | 122x40 | 0 | yes | agrees: `› /rename  rename the current thread` popup |
| `cmd_fork_prefix` | `/fork` | 122x40 | 2 | no | agrees: `› /fork  fork the current chat` popup |
| `cmd_compact_prefix` | `/compact` | 122x40 | 2 | no | agrees: `› /compact  summarize conversation...` popup |
| `cmd_copy_prefix` | `/copy` | 122x40 | 2 | no | agrees: `› /copy  copy the last response...` popup |
| `cmd_export_prefix` | `/export` | 122x40 | 2 | no | agrees: `› /export  export the conversation...` popup |
| `exec_approval_open` | stub turn -> exec_command require_escalated | 122x40 | 9 | no | agrees: unboxed approval modal; differs on shortcut suffix `(y)`/`(p)`/`(esc)` & `Environment: local` |
| `exec_approval_moved` | stub turn -> exec approval + Down | 122x40 | 9 | no | agrees: selection moves to choice 2; differs on shortcut suffix & `Environment: local` |
| `exec_approval_answered` | stub turn -> exec approval + Enter | 122x40 | 6 | no | agrees: approves & completes turn; differs on `Worked for Ns` summary & `✔ You approved` cell |
| `patch_approval_open` | stub turn -> apply_patch under read-only | 122x40 | 3 | no | read-only blocks apply_patch directly; differs on `Worked for <1s` vs tool card |
| `full_turn_122x40` | stub turn (reasoning+exec+plan+patch+markdown) | 122x40 | 36 | no | agrees on `• ` answer & bullets; differs on collapsed `Worked for` vs expanded tool cards, code fence, table rules |
| `full_turn_80x24` | stub turn (reasoning+exec+plan+patch+markdown) | 80x24 | 21 | no | agrees on `• ` answer & bullets; differs on code fence & table rules at 80x24 |
