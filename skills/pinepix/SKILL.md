---
name: pinepix
description: >-
  Generate images, videos, speech, video translations, and e-commerce PDP
  visuals, and run viral-video remakes via the Pine Pix CLI. Use when the user asks to create,
  edit, translate, or batch-render media with Pine Pix, inspect Pine Pix
  credits/models/jobs/remakes, or stage local files for Pine Pix generation.
---

# Pine Pix CLI Skill

Use the `pinepix` single-binary CLI with `--output json` for every command. `stdout` returns one structured JSON envelope (`schemaVersion: "1"`); `stderr` carries links, progress, and diagnostics.

## Standard Execution Loop

1. **Orient once per session**: run `pinepix briefing --output json` to check default models, announcements, and CLI upgrade hints. Whenever **any** command returns `.meta.update`, `.data.upgradeHint`, a newer-version notice on `stderr`, or exit `13` with `CLI_UPGRADE_REQUIRED`, proactively ask the user: *"A newer Pine Pix CLI version (`<current>` -> `<latest>`) is available. Would you like me to upgrade it now?"*. Only after the user agrees, run `pinepix upgrade --yes --output json` (it verifies SHA-256, atomically updates the binary, and refreshes these skills; if an older installation lacks `pinepix upgrade`, fall back to the platform installer command in `upgradeHint`). For unfamiliar flags, run `pinepix schema <subcmd> --output json` instead of guessing.
2. **Ensure authentication**: if any command exits `11` (`AUTH_REQUIRED`), follow [`references/auth-and-safety.md`](references/auth-and-safety.md) (Device Flow `auth login` + `auth wait --device-code`, or stdin `auth set-key`). Never paste tokens or API keys into shell arguments or files.
3. **Lock visual brief before generating**: before the first new image, video, drama, or PDP generation call, verify that the user has specified the **visual style** (e.g. live-action photorealistic, cinematic film, 3D animated/comic-drama, 2D anime) and **aspect ratio** (plus voice/audio strategy for multi-shot or speaking videos). If any of these are missing and not already locked by user-supplied style reference frames, stop and ask the user once in a compact brief—wait for explicit confirmation before submitting any generation job. When a virtual/cartoon IP or mascot appears alongside humans, explicitly ask whether to render **live-action with a CG character** or **fully animated**, rather than assuming animation. Skip this gate for pure post-processing (`trim`, `erase`, `enhance`, `reframe`, `remove-bg`, `outpaint`, `translate`, `voice`) or when the user already specified the style.
4. **Stage local assets first**: upload local reference images/videos/audio or remote HTTP(S) URLs concurrently with `pinepix media stage <file-or-url...> --output json`. The CLI runs a two-step presigned upload + confirm flow (marked temporary so it does not pollute permanent libraries) and returns real Snowflake `assetId`s ready for `--first-frame`, `--last-frame`, `--ref`, `--ref-video`, `--ref-audio`, `--source`, or `--video`. To inspect or keep assets permanently, use `pinepix media list|get|promote|delete`.
5. **Estimate before spending**: run `pinepix estimate --type <image|video|remove-background|dub|translate> --model <m> [--resolution <r>] [--duration <s>] [--aspect-ratio <ar>] [--asset-id <id>] --output json` for multi-asset, dub, translate, or video workloads.
6. **Submit with ceiling, idempotency, and task attribution**:
   - Pass `--credit-ceiling <n>` when the user already approved a budget, or let the server enforce its threshold.
   - Specify `--resolution` on `image run` (default `1K`) or `video run` when quality matters.
   - For fast image jobs (`image run|edit|outpaint|remove-bg`, typically 30-90s), **do not** pass `--no-wait`: pass `--out <path>` (or `--out-dir <dir>` when `--count > 1`) so submit, wait, and atomic download finish in one command without extra agent turns.
   - Use `--no-wait` for long video/translate/drama jobs, then follow up with `pinepix job watch <jobId> --out <path> --output json` (or `--out-dir <dir>`) to wait and download in one step (or `pinepix ai-task watch <taskId> --output json` for async AI tasks like `pdp plan`/`pdp generate`/`product selling-points`).
   - For multi-step work, pass global `--task <key>` (or export `PINEPIX_TASK`) so related jobs share `X-Pinepix-Task`. Reconcile with `pinepix task list --output json` and `pinepix task billing <taskKey> --output json`.
   - When the user approved a total for multi-step work, also pass `--task-credit-budget <n>` (or export `PINEPIX_TASK_CREDIT_BUDGET`). The server rejects any job that would take the task past it.
7. **Verify local delivery**: for one-step generation/watch commands with `--out` / `--out-dir`, confirm `.data.download.bytesWritten > 0` (or every entry in `.data.downloads[]`) before reporting completion. If a job finished without `--out`/`--out-dir` or its download step failed (`error.details.downloaded == false`), fetch outputs via `pinepix job download <jobId> --out <path> [--asset-id <id>] --output json` (single-file returns `.data.bytesWritten > 0`) or `--all --out-dir <dir>` (returns `.data.downloads[]`) — never resubmit a succeeded job.

## Semantic Exit Codes (Mandatory Actions)

| Exit Code | Meaning | Required Next Action |
| :---: | :--- | :--- |
| `0` | Success | Read `.data` (use `--jq` on large payloads). |
| `1` | Failure, including a watched job or AI task that ended as `FAILED` / `CANCELLED` (`JOB_FAILED`, `JOB_CANCELLED`, `TASK_FAILED`, `TASK_CANCELLED`) | Never blindly replay a write. If `error.details.outcomeUnknown` is true, the request may have gone through: retry only with the returned `idempotencyKey`, or check the current state if none is returned. After a failed job, a new attempt needs a new key. |
| `2` | Invalid arguments/schema | Inspect `pinepix schema <subcmd> --output json`, fix flags, and retry. |
| `10` | **Human confirmation required** | Present `error.details` (`estimatedCredits`, `minimumCreditCeiling`, `currentAvailableCredits`, `rechargeUrl`, or upgrade `currentVersion`/`targetVersion`) to the user. After explicit approval, retry with `--credit-ceiling <n>` and the exact returned `--idempotency-key` (or `--yes` for `upgrade` / `job cancel` / `media delete` / `drama episode delete`, `--overwrite` for `REMAKE_OVERWRITE_CONFIRM_REQUIRED`, or re-submit after confirming updated pricing for `CHARACTER_PRICE_CHANGED`). For `TASK_BUDGET_EXCEEDED`, show `committedCredits`, `estimatedCredits`, and `minimumTaskCreditBudget`, and raise `--task-credit-budget` only after approval. |
| `11` | **Authentication required** | Run `pinepix auth login` + `pinepix auth wait --device-code <code>` and resume. |
| `13` | **Policy / balance / limit blocked** | Stop immediately and report the exact reason (recharge link, plan upgrade, content safety block `AI_CONTENT_BLOCKED`, or contact team admin; for `CLI_UPGRADE_REQUIRED`, ask the user to confirm upgrading with `pinepix upgrade --yes --output json`). Do not retry as-is. |
| `20` | **Wait timed out** | Keep waiting with the same `jobId` (`pinepix job watch <jobId> [--out <path> \| --out-dir <dir>]`), `taskId` (`pinepix ai-task watch <taskId>`), or `deviceCode` (`pinepix auth wait --device-code <code>`). Never resubmit. |

## References & Companion Skills (Load Only When Needed)

- Authentication, headless Linux `PINEPIX_API_KEY` / `PINEPIX_CREDENTIAL_STORAGE=file`, multi-profile management: [`references/auth-and-safety.md`](references/auth-and-safety.md)
- Video batching, voice dub/replace, zero-credit FlowCanvas draft layout (`canvas draft`), FlowCanvas sync, team space: [`references/workflows.md`](references/workflows.md)
- Multi-shot script-to-video continuity (style & Master Frame sign-off, 60/40 casting sheets, 5-point stage empty shots, `2×2` scene multi-view, 180° SpatialBible + Cut Bridge, keyframe-first, tail-frame handoff, voice anchoring, FFmpeg loudnorm concat): [`references/video-continuity.md`](references/video-continuity.md) — **load before planning or generating any 2+ shot video sequence**
- E-commerce & growth pipelines (Remake / Translate / PDP): companion skill `pinepix-commerce`
- Multi-episode drama Markdown/JSON sync & shot production: companion skill `pinepix-drama`
