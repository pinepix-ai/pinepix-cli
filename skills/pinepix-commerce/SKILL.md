---
name: pinepix-commerce
description: >-
  Run Pine Pix e-commerce and social growth media pipelines via CLI: running
  viral-video remakes step by step, fast and multi-speaker video translation with lip-sync, and
  structured product detail page (PDP) visual planning and batch generation.
  Use when the user asks about a viral-video remake, to localize videos into
  other languages, or generate an e-commerce PDP image set.
---

# Pine Pix Commerce & Social Pipelines Skill

Use this skill together with the core `pinepix` CLI (`--output json` on every call). Always stage local files first (`pinepix media stage ...`) and respect exit codes (`10` = ask human for credit ceiling approval, `11` = login, `13` = stop on balance/policy block, `20` = resume polling without resubmitting).

## 0. Product & Character Libraries (`pinepix product` / `pinepix character`)

Before quoting remakes or launching PDP plans, look up or create reusable product and character IDs:
```bash
pinepix product list --keyword "serum" --output json
pinepix product create --name "Vitamin C Glow Serum" --image <img1> --image <img2> \
  --selling-point "15% L-ascorbic acid" --output json
pinepix product selling-points --product-id <productId> --output json
pinepix product build-facts <productId> --output json
pinepix product confirm-facts <productId> --facts '{"items":[{"claim":"15% L-ascorbic acid","source":"label"}],"summary":"Brightening serum"}' --output json

pinepix character list --output json
pinepix character voices --lang en --output json
pinepix character create --name "Luna" --main-asset <portraitAssetId> --output json
```

## 1. Viral-Video Remake (`pinepix remake`)

There are two kinds of remake project:

- **Step by step (`pinepix remake step`)**: every step runs from the CLI, including choosing replacement characters, and `--credit-ceiling` caps each paid step. Use this by default.
- **Managed**: the server runs all steps and spends credits in the background, which a per-command ceiling cannot cap. The CLI can quote, track, stop, and export it, but the user must start, resume, or assign people on the Video Remake page of the Pine Pix web app.

### Step by Step

1. Stage the video, then pick models and find the people in it:
   ```bash
   pinepix media stage ./ref.mp4 --output json
   pinepix remake step options --output json
   pinepix remake step people --source-asset <assetId> --language en --output json
   ```
2. Create the project (free). Characters, product, and background images cannot be changed later, so confirm them with the user first. Add `--image-model` only if storyboards are wanted:
   ```bash
   pinepix remake step create --source-asset <assetId> --language en --video-model <code> --image-model <code> \
     --product-id <productId> --character <characterId>=P1 --output json
   ```
   `--link "<Douyin share text>"` replaces `--source-asset`. To replace people from a link, run `create` without characters, take the asset ID from `.data.importJob`, then run `people` and create a second project from that asset.
3. Analyze and write the script (both free). `remake step erase` is an optional paid step before `analyze` that removes burned-in subtitles:
   ```bash
   pinepix remake step analyze <remakeId> --output json
   pinepix remake step script <remakeId> --output json
   ```
4. Show the user the segments from `pinepix remake step get <remakeId> --output json`. Fix lines with `remake step edit <remakeId> --segment <id> --voiceover "..."`, then run `remake step prompts <remakeId>` so the video prompts match.
5. Quote the project and get the user's approval before spending:
   ```bash
   pinepix remake step quote <remakeId> --output json
   ```
   Then cap the whole remake: set `PINEPIX_TASK=remake:<remakeId>` and `PINEPIX_TASK_CREDIT_BUDGET=<approved total>` for every following command (or pass `--task` and `--task-credit-budget`).
6. If an image model is set, draw the storyboards. A batch returns without waiting, so watch each `submitted[].jobId` with `pinepix job watch`:
   ```bash
   pinepix remake step storyboard <remakeId> --credit-ceiling <storyboardCredits> --output json
   ```
7. Generate each segment's video, using that segment's `videoCredits` as the ceiling. Add `--no-wait` to run several at once:
   ```bash
   pinepix remake step video <remakeId> --segment <segmentId> --credit-ceiling <n> --output json
   ```
   To redo one, add `--revision "what to change"`. `--prompt` drops the default reference images, so avoid it when the product or character must stay consistent. Return to an earlier result with `remake step select-version`.
8. When every segment has a video, join them (free) and download, or export a draft:
   ```bash
   pinepix remake step deliver <remakeId> --output json
   pinepix job download <deliverJobId> --out ./remake.mp4 --output json
   pinepix remake export-jianying <remakeId> --target capcut --output json
   ```

- `REMAKE_OVERWRITE_CONFIRM_REQUIRED` means the step would discard paid storyboards or videos. Ask the user before retrying with `--overwrite`.
- After exit `20`, follow `nextAction`; do not submit the step again.
- Exit `1` with `JOB_FAILED` or `JOB_CANCELLED` means the step ended without a result. Read `error.details.job` and `error.details.project`, fix the cause, then run the step again with a new idempotency key.

### Managed

1. Quote it, then ask the user to start it in the web app:
   ```bash
   pinepix remake quote --source-asset <assetId> --product-id <productId> --settings '{"videoModel":"<code>"}' --output json
   ```
2. Track it with `pinepix remake list --output json` / `pinepix remake status <remakeId> --output json`. If status is `WAITING_CONTINUE`, report `pauseReason` and ask the user to continue in the web app.
3. Stop or export it with `pinepix remake stop <remakeId> --output json` / `pinepix remake export-jianying <remakeId> --target capcut --output json`.

## 2. Video Translation & Multi-Speaker Dubbing (`pinepix translate`)

### Fast Single-Call Translation
1. Discover languages and estimate cost:
   ```bash
   pinepix translate languages --output json
   pinepix translate quote --video <assetId> --provider TENCENT_MPS --burn-subtitle --output json
   ```
2. Run translation (use `--no-wait` for long clips, then `pinepix job watch <jobId>`):
   ```bash
   pinepix translate run --video <assetId> --target-lang en --burn-subtitle --credit-ceiling <n> --no-wait --output json
   ```
3. Download finished video, subtitle, or separated audio track:
   ```bash
   pinepix job download <jobId> --out ./out-en.mp4 --output json
   pinepix translate download <jobId> --type subtitle --out ./out-en.srt --output json
   pinepix translate download <jobId> --type audio --out ./out-en.mp3 --output json
   ```

### Multi-Speaker Reviewable Translation (`pinepix translate multi`)
1. Start Phase-A speaker recognition (free):
   ```bash
   pinepix translate multi create --video <assetId> --target-lang en --speakers 2 --output json
   ```
2. Inspect speakers/segments via `pinepix translate status <taskId> --multi --output json`.
3. Confirm Phase-B billable dubbing after user review (or reopen / cancel / resume if revision or retry is needed):
   ```bash
   pinepix translate multi confirm <taskId> --credit-ceiling <n> --output json
   pinepix translate multi reopen <taskId> --output json
   pinepix translate multi cancel <taskId> --output json
   pinepix translate multi resume <taskId> --credit-ceiling <n> --output json
   ```
4. Download multi-speaker subtitles or separated audio:
   ```bash
   pinepix translate download <taskId> --multi --type subtitle --out ./multi-en.srt --output json
   pinepix translate download <taskId> --multi --type audio --out ./multi-en.mp3 --output json
   ```

## 3. E-Commerce PDP Visual Planner (`pinepix pdp`)

1. Stage product photos concurrently (or reuse a saved `--product-id`):
   ```bash
   pinepix media stage ./front.png ./detail.png --output json
   ```
2. Create structured PDP plan (auto-polls `/v1/ai-tasks/{id}`; resume `--no-wait` or exit `20` via `pinepix ai-task watch <taskId>`):
   ```bash
   pinepix pdp plan --product-name "Vitamin C Glow Serum" --language en --country US \
     --selling-point "15% L-ascorbic acid" --selling-point "Dermatologist tested" \
     --product-image <img1> --product-image <img2> --output json
   ```
3. Inspect the generated plan via `pinepix pdp get <planId> --output json`, then batch-render (`--no-wait` returns an `AsyncAiTask` ID resumable with `pinepix ai-task watch <taskId>`; `--clean-base` requests clean-base images):
   ```bash
   pinepix pdp generate --plan-id <planId> --resolution 2K --credit-ceiling <n> --output json
   ```
