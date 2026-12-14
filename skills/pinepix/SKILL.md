---
name: pinepix
description: >-
  Generate images, videos, speech, viral-video remakes, video translations, and
  e-commerce PDP visuals via the PinePix CLI. Use when the user asks to create,
  edit, translate, remake, or batch-render media with PinePix, inspect PinePix
  credits/models/jobs, or stage local files for PinePix generation.
---

# PinePix CLI Skill

Use the `pinepix` single-binary CLI with `--output json` for every command. `stdout` returns one structured JSON envelope (`schemaVersion: "1"`); `stderr` carries links, progress, and diagnostics.

## Standard Execution Loop

1. **Orient once per session**: run `pinepix briefing --output json` to check default models, off-peak `--channel slow` discounts, and CLI upgrade hints. For unfamiliar flags, run `pinepix schema <subcmd> --output json` instead of guessing.
2. **Ensure authentication**: if any command exits `11` (`AUTH_REQUIRED`), follow [`references/auth-and-safety.md`](references/auth-and-safety.md) (Device Flow `auth login` + `auth wait --device-code`, or stdin `auth set-key`). Never paste tokens or API keys into shell arguments or files.
3. **Stage local assets first**: upload local reference images/videos/audio with `pinepix media stage <file...> --output json`. The CLI runs a two-step presigned upload + confirm flow and returns a real Snowflake `assetId` (also exposed as `stagingId`) ready to pass to `--first-frame`, `--last-frame`, `--ref`, or `--source`.
4. **Estimate before spending**: run `pinepix estimate --type <image|video|remove-background> --model <m> --channel <normal|slow> [--resolution <r>] [--duration <s>] [--aspect-ratio <ar>] --output json` (or merge JSON via `--inputs`; `standard` is accepted as an alias for `normal`) for multi-asset or video workloads, and recommend `--channel slow` for non-urgent batches.
5. **Submit with ceiling and idempotency**:
   - Pass `--credit-ceiling <n>` when the user already approved a budget, or let the server enforce its threshold.
   - Specify `--resolution` on `image run` (default `1K`) or `video run` when quality matters.
   - Use `--no-wait` for long video/remake/translate jobs and follow up with `pinepix job watch <jobId> --output json`.
6. **Verify local delivery**: download finished outputs via `pinepix job download <jobId> --out <path> [--asset-id <id>] --output json` (auto-resolves the primary output `assetId` via `/v1/assets/{assetId}/download`, or pick a specific asset with `--asset-id`) and confirm `bytesWritten > 0` and the saved file path before reporting completion.

## Semantic Exit Codes (Mandatory Actions)

| Exit Code | Meaning | Required Next Action |
| :---: | :--- | :--- |
| `0` | Success | Read `.data` (use `--jq` on large payloads). |
| `1` | Generic/unknown error | Never blindly replay a write. Query remote status with the original `jobId` or `idempotencyKey`. |
| `2` | Invalid arguments/schema | Inspect `pinepix schema <subcmd> --output json`, fix flags, and retry. |
| `10` | **Human confirmation required** | Present `error.details` (`estimatedCredits`, `minimumCreditCeiling`, `currentAvailableCredits`, `rechargeUrl`) to the user. After explicit approval, retry with `--credit-ceiling <n>` and the exact returned `--idempotency-key` (or `--yes` for `job cancel`). |
| `11` | **Authentication required** | Run `pinepix auth login` + `pinepix auth wait --device-code <code>` and resume. |
| `13` | **Policy / balance / limit blocked** | Stop immediately and report the exact reason (recharge link, plan upgrade, or contact team admin). Do not retry. |
| `20` | **Wait timed out** | Keep waiting with the same `jobId` (`pinepix job watch <jobId>`) or `deviceCode` (`pinepix auth wait --device-code <code>`). Never resubmit. |

## References (Load Only When Needed)

- Authentication, multi-profile management, and exit-code edge cases: [`references/auth-and-safety.md`](references/auth-and-safety.md)
- Video slow-channel batching, remake/translate/PDP/drama workflows: [`references/workflows.md`](references/workflows.md)
