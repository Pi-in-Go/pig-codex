# Credits

`components/pig-codex` is a pure-Go port of **OpenAI Codex CLI** (`openai/codex`),
https://github.com/openai/codex (Apache-2.0, Copyright 2025 OpenAI).

- Upstream reference: `openai/codex@b5f14a17b3`
- License: Apache License 2.0 (see [`LICENSE`](LICENSE))

This component re-implements Codex configuration discovery (`~/.codex/config.toml` and `.codex/config.toml`, read-only), the V4A `apply_patch` grammar, approval/sandbox policy evaluation, canonical tools (`shell_command`, `apply_patch`, `update_plan`, `view_image`, `request_user_input`), and Codex slash commands on top of the PiG Go Extension SDK (`github.com/MichaelKinsy/PiG/extensions/sdk`).
