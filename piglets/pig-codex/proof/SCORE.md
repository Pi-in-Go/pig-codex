# Pig-Codex Parity Scoreboard (Pass 28)

- **Pass 5 (47 static/picker/slash scenarios)**: 15/47 identical (442 diff lines)
- **Pass 7 (+12 live-turn & approval scenarios)**: 17/61 identical (497 diff lines)
- **Pass 9 (Round 9 closures)**: 24/61 identical (485 diff lines)
- **Pass 10 (Round 10 closures)**: 25/61 identical (483 diff lines)
- **Pass 11 (Round 11 closures)**: 25/61 identical (463 diff lines)
- **Pass 12 (Round 12 closures)**: 26/61 identical (452 diff lines)
- **Pass 13 (Round 13 closures + stub-codex re-records)**: 29/61 identical (437 diff lines)
- **Pass 14 (Round 14 stub-codex re-records)**: 29/61 identical (425 diff lines)
- **Pass 15 (Round 15 picker + MCP + stub re-records)**: 31/61 identical (384 diff lines)
- **Pass 16 (Round 16 dock-source + stub re-records)**: 31/61 identical (370 diff lines across 61 scenarios)
- **Pass 17 (Round 17 patch safety, modals, +10 inventory scenarios)**: 32/61 original (308 diff), 32/71 total (544 diff)
- **Pass 18 (Round 18 offline plugin record, shell matrix, Command Center)**: 33/61 original (296 diff), 33/71 total (504 diff)
- **Pass 19 (Round 19 real apply_patch catalog, dangerous-cmd & Windows tests, honest notices)**: **35/61 identical (282 diff lines) on original 61; 35/71 identical (445 diff lines across 71 scenarios)**
- **Pass 20 (Round 22 patch preview, net/roots sandbox, screens, +10 scenarios)**: **38/61 identical (209 diff lines) on original 61; 38/81 identical (431 diff lines across 81 scenarios)**
- **Pass 21 (Round 23 flaky fix, Linux CI sandbox guard, escalation matrix, 15-case prefix parity, pass22 honest notices & /clear fix)**: **38/61 identical (209 diff lines) on original 61; 38/81 identical (400 diff lines across 81 scenarios)**
- **Pass 22 (Round 24 Starlark .rules parser, untrusted 100-cmd parity, Windows dangerous 20-case parity, +10 pass23 scenarios)**: **38/61 identical (209 diff lines) on original 61; 38/91 identical (478 diff lines across 91 scenarios)**
- **Pass 23 (Round 25 Starlark-in-Go 82-case oracle, untrusted ls prompt, pass23 fixes)**: **38/61 identical (209 diff lines) on original 61; 42/91 identical (435 diff lines across 91 scenarios)**
- **Pass 24 (Round 26 untrusted cloned-repo trust gating, /title & /diff panels, Codex slash popup order)**: **38/61 identical (214 diff lines) on original 61; 42/91 identical (429 diff lines across 91 scenarios)**
- **Pass 25 (Round 28 go-toml/v2 config reader, Folder access trust prompt, /diff right side pane, Command Center alignment, Esc prompt restore, 8-row slash popup)**: **38/61 identical (181 diff lines) on original 61; 44/92 identical (376 diff lines across 92 scenarios)**
- **Pass 26 (Round 29 shell_environment_policy + MCP env filtering, secret audit, Codex /model & /theme pickers, slash popup gating analysis)**: **38/61 identical (145 diff lines) on original 61; 44/92 identical (340 diff lines across 92 scenarios)**
- **Pass 27 (Round 30 refused/unanswered folder-trust audit + `.codex/skills` trust gating, `/status` omitting fake Server row, `/statusline` default `thread-name` + 7-item cap + preview, `/title` subtitle/preview/overflow, `Plan mode (⇧tab to cycle)` footer)**: **40/61 identical (141 diff lines) on original 61; 47/92 identical (330 diff lines across 92 scenarios)**
- **Pass 28 (Round 31 stdio MCP `InheritEnv=false` + `env_vars` + real-child-process test + PiG pin `e7186534`, segment-aware `centerTruncatePath` + unfocused composer hiding closing `key_agents_left` to 0 diff, Plan mode model-change toast closing `key_plan_shift_tab` to 0 diff, unified 12-row `Warnings · 1 of N · Startup` panel for `/warnings` & `F2`, `/diff` side pane header/footer parity, real `/config` panel)**: **40/61 identical (134 diff lines) on original 61; 49/92 identical (308 diff lines across 92 scenarios)**

Normalization strips ANSI escapes, rule borders, braille welcome art, version/model/tmp-path strings, and measured elapsed durations (`[DUR]`) in `Worked for` lines; elapsed times are measured live, never frozen.

| Group | Scenario | Diff Lines | Status |
|---|---|---:|---|
| `pass4` | `cmd_debug_config` | 11 | diff |
| `pass4` | `cmd_diff` | 10 | diff |
| `pass4` | `cmd_init_prefix` | 0 | identical |
| `pass4` | `cmd_mcp` | 8 | diff |
| `pass4` | `cmd_model` | 3 | diff |
| `pass4` | `cmd_model_down_esc` | 0 | identical |
| `pass4` | `cmd_permissions` | 6 | diff |
| `pass4` | `cmd_permissions_down_esc` | 0 | identical |
| `pass4` | `cmd_plan_prefix` | 0 | identical |
| `pass4` | `cmd_plugins` | 0 | identical |
| `pass4` | `cmd_ps` | 0 | identical |
| `pass4` | `cmd_pwd` | 0 | identical |
| `pass4` | `cmd_resume` | 0 | identical |
| `pass4` | `cmd_review` | 0 | identical |
| `pass4` | `cmd_rollout` | 3 | diff |
| `pass4` | `cmd_skills` | 0 | identical |
| `pass4` | `cmd_status` | 0 | identical |
| `pass4` | `cmd_statusline` | 0 | identical |
| `pass4` | `cmd_stop` | 0 | identical |
| `pass4` | `cmd_theme` | 17 | diff |
| `pass4` | `cmd_warnings` | 4 | diff |
| `pass4` | `key_bash_bang` | 0 | identical |
| `pass4` | `key_mention_at` | 1 | diff |
| `pass4` | `key_shortcuts_esc` | 0 | identical |
| `pass4` | `key_shortcuts_qmark` | 0 | identical |
| `pass4` | `key_skill_dollar` | 0 | identical |
| `pass4` | `slash_popup` | 12 | diff |
| `pass4` | `slash_popup_down` | 14 | diff |
| `pass4` | `slash_popup_esc` | 0 | identical |
| `pass4` | `startup_122x40` | 0 | identical |
| `pass4-80x24` | `cmd_status_80x24` | 1 | diff |
| `pass4-80x24` | `key_shortcuts_80x24` | 2 | diff |
| `pass4-80x24` | `slash_popup_80x24` | 13 | diff |
| `pass4-80x24` | `startup_80x24` | 0 | identical |
| `pass4-100x30` | `cmd_permissions_100x30` | 7 | diff |
| `pass4-100x30` | `cmd_pwd_100x30` | 0 | identical |
| `pass4-100x30` | `slash_popup_100x30` | 12 | diff |
| `pass4-100x30` | `startup_100x30` | 0 | identical |
| `pass5` | `cmd_cd_dot` | 3 | diff |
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
| `pass7` | `patch_approval_answered` | 0 | identical |
| `pass7` | `patch_approval_moved` | 0 | identical |
| `pass7` | `patch_approval_open` | 0 | identical |
| `pass7` | `turn_failing_cmd` | 0 | identical |
| `pass7` | `turn_multi_patch` | 0 | identical |
| `pass7` | `turn_two_turns` | 4 | diff |
| `pass7-80x24` | `full_turn_80x24` | 2 | diff |
| `pass7-100x30` | `full_turn_100x30` | 3 | diff |
| `pass17` | `cmd_config` | 7 | diff |
| `pass17` | `cmd_experimental` | 13 | diff |
| `pass17` | `cmd_feedback` | 11 | diff |
| `pass17` | `cmd_hooks` | 15 | diff |
| `pass17` | `cmd_keymap` | 35 | diff |
| `pass17` | `cmd_memories` | 9 | diff |
| `pass17` | `cmd_title` | 0 | identical |
| `pass17` | `key_agents_left` | 0 | identical |
| `pass17` | `key_plan_shift_tab` | 0 | identical |
| `pass17` | `key_warnings_f2` | 4 | diff |
| `pass22` | `cmd_apps` | 5 | diff |
| `pass22` | `cmd_clear` | 5 | diff |
| `pass22` | `cmd_daemon` | 6 | diff |
| `pass22` | `cmd_mention` | 6 | diff |
| `pass22` | `cmd_new` | 6 | diff |
| `pass22` | `cmd_presets` | 6 | diff |
| `pass22` | `cmd_usage` | 6 | diff |
| `pass22` | `cmd_vim` | 5 | diff |
| `pass22` | `key_history_ctrl_r` | 1 | diff |
| `pass22` | `key_transcript_ctrl_t` | 1 | diff |
| `pass23` | `cmd_archive` | 6 | diff |
| `pass23` | `cmd_recap` | 6 | diff |
| `pass23` | `cmd_side` | 6 | diff |
| `pass23` | `cmd_voice` | 6 | diff |
| `pass23` | `cmd_worktree` | 6 | diff |
| `pass23` | `turn_cmd_fail_detail` | 0 | identical |
| `pass23` | `turn_cmd_interrupted` | 0 | identical |
| `pass23` | `turn_cmd_long_output` | 0 | identical |
| `pass23` | `turn_patch_then_cmd` | 0 | identical |
| `pass23` | `turn_two_cmds` | 0 | identical |
| `pass25` | `trust_prompt` | 0 | identical |
