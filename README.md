<p align="center">
  <img src="https://raw.githubusercontent.com/Pi-in-Go/pig-codex/main/assets/card.webp" alt="pig-codex — PiG Piglet" width="100%">
</p>

<h1 align="center">pig-codex</h1>

<p align="center">
  Unofficial Go port of OpenAI Codex CLI as a fused PiG Piglet.
</p>

<p align="center">
  <a href="https://github.com/Pi-in-Go/pig-codex/actions/workflows/ci.yml"><img src="https://github.com/Pi-in-Go/pig-codex/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <img src="https://img.shields.io/badge/Go-1.26+-00ADD8" alt="Go: 1.26+">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-blue" alt="License: MIT"></a>
  <br>
  <a href="https://github.com/openai/codex"><img src="https://img.shields.io/badge/Upstream-openai/codex%20cfbdbdcc-8A2BE2" alt="Upstream: openai/codex cfbdbdcc"></a>
  <a href="https://pi-in-go.dev"><img src="https://img.shields.io/badge/PiG-1.0.0%20%2F%20SDK%20v0.9.6-25c99b" alt="PiG: pi-in-go.dev"></a>
</p>

---

`pig-codex` ports [OpenAI Codex CLI](https://github.com/openai/codex) (`rust-v0.180.0` / `cfbdbdcc`, Apache-2.0) to [PiG](https://github.com/Pi-in-Go/PiG) 1.0.0 (Go SDK v0.9.6) as a single Go binary with a terminal frontend, Tern native surface support, and read-only `~/.codex/config.toml` drop-in loading.

## Build and run

Requires Go 1.26+ and a matching `pig` binary.

```sh
mkdir -p dist/staged/piglets/pig-codex/packages
cp -R piglets/pig-codex/. dist/staged/piglets/pig-codex/
cp -R components/pig-codex dist/staged/piglets/pig-codex/packages/pig-codex
sed 's|local:\.\./\.\./components/pig-codex|local:./packages/pig-codex|g' \
  piglets/pig-codex/piglet.yaml > dist/staged/piglets/pig-codex/piglet.yaml

pig piglet validate dist/staged/piglets/pig-codex/piglet.yaml
pig piglet build dist/staged/piglets/pig-codex/piglet.yaml --format binary --out ./pig-codex
./pig-codex
```

## What is included

| Surface | Details |
| --- | --- |
| Tools | `shell_command`, `exec_command`, `apply_patch` (V4A grammar), `update_plan`, `view_image`, `request_user_input` |
| Config drop-in | Read-only `~/.codex/config.toml` and `.codex/config.toml` (never modifies `CODEX_HOME`); configured MCP servers start after project trust; `model_verbosity`, `model_reasoning_summary`, `approvals_reviewer`, and monthly spend limit |
| Sandbox & approvals | `untrusted`, `on-failure`, `on-request`, `never` paired with `read-only`, `workspace-write`, `danger-full-access` and OS process sandboxing; automatic approval review default for eligible `workspace-write` sessions; symlink-preserving read-only sandbox rules |
| Commands | `/status` (monthly spend 70%/85% warnings), `/diff`, `/plan`, `/goal`, `/persistent`, `/approvals`, `/sandbox`, `/model`, `/effort`, `/statusline` (custom MCP footer), `/debug-config`, `/review` with `--effort`/`--verbosity`/`--reasoning-summary` |

## Layout

```text
components/pig-codex/   Go extension (tools, config loader, sandbox policy, prompts, commands)
piglets/pig-codex/      Piglet manifest, terminal + Tern frontend, PARITY.md, proof/
```

## Test

```sh
go -C components/pig-codex/extensions/pig-codex test -count=1 ./...
go -C piglets/pig-codex/frontend test -count=1 ./...
```

## Upstream and license

Unofficial Go port of [openai/codex](https://github.com/openai/codex); not affiliated with or endorsed by OpenAI. See [`LICENSE`](LICENSE), [`components/pig-codex/provenance.json`](components/pig-codex/provenance.json), and [`piglets/pig-codex/PARITY.md`](piglets/pig-codex/PARITY.md).

## Trademark

Pig is an independent project inspired by Pi. Pi is a trademark of Earendil Inc. Pig is not affiliated with, endorsed by, or sponsored by Earendil Inc.
