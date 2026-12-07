# Pig-Codex Parity Scoreboard (Pass 16)

- **Pass 5 (47 static/picker/slash scenarios)**: 15/47 identical (442 diff lines)
- **Pass 7 (+12 live-turn & approval scenarios)**: 17/61 identical (497 diff lines)
- **Pass 9 (Round 9 closures)**: 24/61 identical (485 diff lines)
- **Pass 10 (Round 10 closures)**: 25/61 identical (483 diff lines)
- **Pass 11 (Round 11 closures)**: 25/61 identical (463 diff lines)
- **Pass 12 (Round 12 closures)**: 26/61 identical (452 diff lines)
- **Pass 13 (Round 13 closures + stub-codex re-records)**: 29/61 identical (437 diff lines)
- **Pass 14 (Round 14 stub-codex re-records)**: 29/61 identical (425 diff lines)
- **Pass 15 (Round 15 picker + MCP + stub re-records)**: 31/61 identical (384 diff lines)
- **Pass 16 (Round 16 dock-source + stub re-records)**: **31/61 identical (370 diff lines across 61 scenarios)**

Normalization strips ANSI escapes, rule borders, braille welcome art, version/model/tmp-path strings, and measured elapsed durations (`[DUR]`) in `Worked for` lines; elapsed times are measured live, never frozen.

| Group | Scenario | Diff Lines | Status |
|---|---|---:|---|
| `pass4` | `cmd_debug_config` | 25 | diff |
| `pass4` | `cmd_diff` | 45 | diff |
| `pass4` | `cmd_init_prefix` | 0 | identical |
| `pass4` | `cmd_mcp` | 8 | diff |
| `pass4` | `cmd_model` | 43 | diff |
| `pass4` | `cmd_model_down_esc` | 0 | identical |
| `pass4` | `cmd_permissions` | 6 | diff |
| `pass4` | `cmd_permissions_down_esc` | 0 | identical |
| `pass4` | `cmd_plan_prefix` | 0 | identical |
| `pass4` | `cmd_plugins` | 10 | diff |
| `pass4` | `cmd_ps` | 0 | identical |
| `pass4` | `cmd_pwd` | 0 | identical |
| `pass4` | `cmd_resume` | 16 | diff |
| `pass4` | `cmd_review` | 0 | identical |
| `pass4` | `cmd_rollout` | 3 | diff |
| `pass4` | `cmd_skills` | 0 | identical |
| `pass4` | `cmd_status` | 20 | diff |
| `pass4` | `cmd_statusline` | 15 | diff |
| `pass4` | `cmd_stop` | 0 | identical |
| `pass4` | `cmd_theme` | 20 | diff |
| `pass4` | `cmd_warnings` | 7 | diff |
| `pass4` | `key_bash_bang` | 0 | identical |
| `pass4` | `key_mention_at` | 1 | diff |
| `pass4` | `key_shortcuts_esc` | 0 | identical |
| `pass4` | `key_shortcuts_qmark` | 23 | diff |
| `pass4` | `key_skill_dollar` | 0 | identical |
| `pass4` | `slash_popup` | 5 | diff |
| `pass4` | `slash_popup_down` | 13 | diff |
| `pass4` | `slash_popup_esc` | 0 | identical |
| `pass4` | `startup_122x40` | 0 | identical |
| `pass4-80x24` | `cmd_status_80x24` | 20 | diff |
| `pass4-80x24` | `key_shortcuts_80x24` | 23 | diff |
| `pass4-80x24` | `slash_popup_80x24` | 13 | diff |
| `pass4-80x24` | `startup_80x24` | 0 | identical |
| `pass4-100x30` | `cmd_permissions_100x30` | 7 | diff |
| `pass4-100x30` | `cmd_pwd_100x30` | 0 | identical |
| `pass4-100x30` | `slash_popup_100x30` | 5 | diff |
| `pass4-100x30` | `startup_100x30` | 0 | identical |
| `pass5` | `cmd_cd_dot` | 4 | diff |
| `pass5` | `cmd_compact_prefix` | 0 | identical |
| `pass5` | `cmd_copy_prefix` | 0 | identical |
| `pass5` | `cmd_export_prefix` | 0 | identical |
| `pass5` | `cmd_fork_prefix` | 0 | identical |
| `pass5` | `cmd_rename_prefix` | 0 | identical |
| `pass5` | `cmd_resume_down_esc` | 0 | identical |
| `pass5` | `cmd_review_down_esc` | 0 | identical |
| `pass5` | `cmd_theme_down_esc` | 0 | identical |
| `pass5` | `key_bash_bang` | 0 | identical |
| `pass5` | `key_mention_at` | 1 | diff |
| `pass7` | `exec_approval_answered` | 0 | identical |
| `pass7` | `exec_approval_moved` | 0 | identical |
| `pass7` | `exec_approval_open` | 0 | identical |
| `pass7` | `full_turn_122x40` | 0 | identical |
| `pass7` | `patch_approval_answered` | 2 | diff |
| `pass7` | `patch_approval_moved` | 12 | diff |
| `pass7` | `patch_approval_open` | 12 | diff |
| `pass7` | `turn_failing_cmd` | 0 | identical |
| `pass7` | `turn_multi_patch` | 2 | diff |
| `pass7` | `turn_two_turns` | 4 | diff |
| `pass7-80x24` | `full_turn_80x24` | 2 | diff |
| `pass7-100x30` | `full_turn_100x30` | 3 | diff |
