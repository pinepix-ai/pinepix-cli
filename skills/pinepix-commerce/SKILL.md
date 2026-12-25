---
name: pinepix-commerce
description: >-
  Run Pine Pix e-commerce and social growth media pipelines via CLI: quoting,
  tracking, and exporting viral-video remakes, fast and multi-speaker video translation with lip-sync, and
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
pinepix product confirm-facts <productId> --facts '{"brand":"Pine"}' --output json

pinepix character list --output json
pinepix character voices --lang en --output json
pinepix character create --name "Luna" --main-asset <portraitAssetId> --output json
```

## 1. Viral-Video Managed Remake (`pinepix remake`)

Managed remakes spend credits over many background steps, which a per-command credit ceiling cannot cap. The CLI therefore cannot start, resume, or assign people to a remake; the user does that on the Video Remake page of the Pine Pix web app. The CLI covers the steps around it:

1. Quote credits from a staged reference video:
   ```bash
   pinepix media stage ./ref.mp4 --output json
   pinepix remake quote --source-asset <assetId> --product-id <productId> --output json
   ```
2. Give the user the quote and ask them to start the remake in the web app.
3. Find and track the project, then export it:
   - `pinepix remake list --output json` / `pinepix remake status <remakeId> --output json`
   - If status is `WAITING_CONTINUE`, report `pauseReason` and ask the user to continue in the web app.
   - `pinepix remake stop <remakeId> --output json`
   - `pinepix remake export-jianying <remakeId> --target capcut --output json`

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
