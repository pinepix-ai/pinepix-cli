---
name: pinepix-commerce
description: >-
  Run Pine Pix e-commerce and social growth media pipelines via CLI: viral-video
  managed remakes, fast and multi-speaker video translation with lip-sync, and
  structured product detail page (PDP) visual planning and batch generation.
  Use when the user asks to remake a viral product video, localize videos into
  other languages, or generate an e-commerce PDP image set.
---

# Pine Pix Commerce & Social Pipelines Skill

Use this skill together with the core `pinepix` CLI (`--output json` on every call). Always stage local files first (`pinepix media stage ...`) and respect exit codes (`10` = ask human for credit ceiling approval, `11` = login, `13` = stop on balance/policy block, `20` = resume polling without resubmitting).

## 1. Viral-Video Managed Remake (`pinepix remake`)

1. Stage the reference video (or pass Douyin / TikTok share text, URL, or video ID via `--douyin`):
   ```bash
   pinepix media stage ./ref.mp4 --output json
   ```
2. Quote credits first:
   ```bash
   pinepix remake quote --source-asset <assetId> --product-id <productId> --output json
   ```
3. Launch the cloud-managed remake project:
   ```bash
   pinepix remake run --source-asset <assetId> --product-id <productId> --language en --country US --credit-ceiling <n> --output json
   ```
4. Track or control execution:
   - `pinepix remake status <remakeId> --output json`
   - `pinepix remake stop <remakeId> --output json`
   - `pinepix remake resume <remakeId> --output json`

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
3. Download finished video via `pinepix job download <jobId> --out ./out-en.mp4 --output json`.

### Multi-Speaker Reviewable Translation (`pinepix translate multi`)
1. Start Phase-A speaker recognition (free):
   ```bash
   pinepix translate multi create --video <assetId> --target-lang en --speakers 2 --output json
   ```
2. Inspect speakers/segments via `pinepix translate status <taskId> --multi --output json`.
3. Confirm Phase-B billable dubbing after user review:
   ```bash
   pinepix translate multi confirm <taskId> --credit-ceiling <n> --output json
   ```

## 3. E-Commerce PDP Visual Planner (`pinepix pdp`)

1. Stage product photos concurrently:
   ```bash
   pinepix media stage ./front.png ./detail.png --output json
   ```
2. Create structured PDP plan (auto-polls `/v1/ai-tasks/{id}`):
   ```bash
   pinepix pdp plan --product-name "Vitamin C Glow Serum" --language en --country US \
     --selling-point "15% L-ascorbic acid" --selling-point "Dermatologist tested" \
     --product-image <img1> --product-image <img2> --output json
   ```
3. Inspect the generated plan via `pinepix pdp get <planId> --output json`, then batch-render. `pdp generate` submits `POST /v1/product-plans/{planId}/generate-batch-jobs` and polls `/v1/ai-tasks/{id}` until terminal (use `--no-wait` to return immediately; `--clean-base` requests clean-base images):
   ```bash
   pinepix pdp generate --plan-id <planId> --resolution 2K --credit-ceiling <n> --output json
   ```
