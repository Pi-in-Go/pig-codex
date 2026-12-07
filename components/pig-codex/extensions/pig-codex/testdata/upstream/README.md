# Upstream Pinned Fixtures (`openai/codex@b5f14a17b37bfe554022d900ba130227377fc5f1`)

These fixtures pin the model-visible tool declarations and prompt templates from
`openai/codex` at commit `b5f14a17b37bfe554022d900ba130227377fc5f1` (Apache-2.0;
see repository `NOTICE` and `licenses/Apache-2.0.txt`).

## Regeneration Procedure

Given a local checkout of `openai/codex` at `b5f14a17b37bfe554022d900ba130227377fc5f1`
pointed to by `$UPSTREAM_CODEX`:

1. **Prompt templates (`prompts/*`)**:
   Copy each template verbatim from `$UPSTREAM_CODEX`:
   - `prompts/plan.md` ← `codex-rs/collaboration-mode-templates/templates/plan.md`
   - `prompts/default.md` ← `codex-rs/collaboration-mode-templates/templates/default.md`
   - `prompts/sandbox_read_only.md` ← `codex-rs/prompts/templates/permissions/sandbox_mode/read_only.md`
   - `prompts/sandbox_workspace_write.md` ← `codex-rs/prompts/templates/permissions/sandbox_mode/workspace_write.md`
   - `prompts/sandbox_danger_full_access.md` ← `codex-rs/prompts/templates/permissions/sandbox_mode/danger_full_access.md`
   - `prompts/approval_on_request.md` ← `codex-rs/prompts/templates/permissions/approval_policy/on_request.md`
   - `prompts/approval_on_request_rule_request_permission.md` ← `codex-rs/prompts/templates/permissions/approval_policy/on_request_rule_request_permission.md`
   - `prompts/approval_unless_trusted.md` ← `codex-rs/prompts/templates/permissions/approval_policy/unless_trusted.md`
   - `prompts/approval_never.md` ← `codex-rs/prompts/templates/permissions/approval_policy/never.md`
   - `prompts/approved_prefixes.md` ← `codex-rs/prompts/templates/permissions/approved_prefixes.md`
   - `prompts/compact_prompt.md` ← `codex-rs/prompts/templates/compact/prompt.md`
   - `prompts/compact_summary_prefix.md` ← `codex-rs/prompts/templates/compact/summary_prefix.md`
   - `prompts/review_rubric.md` ← `codex-rs/prompts/templates/review/rubric.md`
   - `prompts/apply_patch.lark` ← `codex-rs/core/assets/tools/apply_patch.lark`
   - `prompts/base_instructions_default.md` ← extracted from `codex-rs/models-manager/models.json`:
     ```sh
     python3 -c '
     import json, os
     models = json.load(open(os.path.join(os.environ["UPSTREAM_CODEX"], "codex-rs/models-manager/models.json")))["models"]
     m = min(models, key=lambda x: x.get("priority", 9999))
     open("testdata/upstream/prompts/base_instructions_default.md", "w").write(m["model_messages"]["instructions_template"])
     '
     ```

2. **Tool declarations (`tools_default_family.json`)**:
   Generated from the default POSIX feature set in `codex-rs/features/src/lib.rs`
   (`ShellTool=true`, `UnifiedExec=true`, `UnifiedExecTty=true`, `ViewImage=true`,
   `UnifiedImageBudget=true`, `ExecPermissionApprovals=false`, `RequestPermissionsTool=false`,
   `PerEnvironmentContext=false`, `DefaultModeRequestUserInput=false`) and the
   registration order and builders in:
   - `codex-rs/core/src/tools/spec_plan.rs` (`add_core_tool_sources`)
   - `codex-rs/core/src/tools/handlers/shell_spec.rs` (`create_exec_command_tool`, `create_write_stdin_tool`, `create_request_permissions_tool`)
   - `codex-rs/core/src/tools/handlers/mcp_resource_spec.rs` (`create_list_mcp_resources_tool`, `create_list_mcp_resource_templates_tool`, `create_read_mcp_resource_tool`)
   - `codex-rs/core/src/tools/handlers/plan_spec.rs` (`create_update_plan_tool`)
   - `codex-rs/core/src/tools/handlers/request_user_input_spec.rs` (`create_request_user_input_tool`)
   - `codex-rs/core/src/tools/handlers/apply_patch_spec.rs` (`create_apply_patch_freeform_tool`)
   - `codex-rs/core/src/tools/handlers/view_image_spec.rs` (`create_view_image_tool`)
   - `codex-rs/core/src/tools/handlers/mod.rs` (`LEGACY_ENVIRONMENT_ID_DESCRIPTION`)

   Serialized with `json.dump(..., indent=2, sort_keys=True)`.
   Verify against the Go implementation with:
   ```sh
   go test -v -run 'TestDeclaredToolsMatchPinnedUpstreamFixture|TestPromptTemplatesMatchPinnedUpstreamFixtures' ./...
   ```
