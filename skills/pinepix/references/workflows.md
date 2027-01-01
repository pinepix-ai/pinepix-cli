# Pine Pix Creative Workflows Reference

## Image & Video Generation (With Local References)

```bash
# 1. Two-step stage local reference files (stage -> presigned PUT -> confirm -> real assetId)
pinepix media stage ./product.png ./style-ref.jpg --output json --jq '.data.staged[].assetId'

# 2. Estimate
pinepix estimate --type video --model seedance-2.0 --resolution 1080p --duration 5 --aspect-ratio 9:16 --output json

# 3. Submit without blocking long shell timeouts (pass a keyframe via --ref so it can combine with character/audio refs; --first-frame/--last-frame cannot mix with --ref*)
pinepix video run \
  --prompt "Smooth macro orbit around @Image 1 amber glass bottle under warm studio rim light" \
  --resolution 1080p \
  --ref 190000000000000001 \
  --credit-ceiling 80 \
  --no-wait \
  --output json

# 4. Watch and download in one step (resume with same command on exit 20)
pinepix job watch 190000000000000999 --timeout 10m --out ./out/clip-01.mp4 --output json

# 5. Standalone atomic download when needed (use --all --out-dir for multi-image jobs)
pinepix job download 190000000000000888 --all --out-dir ./out/batch --output json
```

## Image Generation, Editing, Video Post-Processing, Dubbing & Assets

- **Model selection**: `image run`, `image edit`, and `video run` use a server-provided default when `--model` is omitted and report it as `.data.model`. Pass `--model <key>` (from `pinepix model list`) when the user picked one or you already ran `pinepix estimate` for it.
- **Image generation (one-step wait + download)**: `pinepix image run --prompt "..." --resolution 2K --aspect-ratio 3:4 --ref <assetId> --out ./out/design.png --output json` (or `--count 2 --out-dir ./out/batch`). Omit `--no-wait` for image jobs so submit, wait, and download finish in one turn.
- **Image edit / outpaint / remove-bg**: `pinepix image edit --source <assetId> --prompt "..." [--mask <maskAssetId>] --out ./out/edited.png --output json`, `pinepix image outpaint --source <assetId> --aspect-ratio 16:9 --out ./out/wide.png --output json`, `pinepix image remove-bg --source <assetId> --out ./out/cutout.png --output json`
- **Video reference inputs**: `pinepix video run --prompt "..." --ref <imgId> --ref-video <vidId> --ref-audio <audId> --output json` (`--first-frame`/`--last-frame` are mutually exclusive with `--ref`/`--ref-video`/`--ref-audio`, and Seedance models require both `--first-frame` and `--last-frame` together). For multi-shot script-to-video continuity (style & Master Frame sign-off, shot breakdown, keyframe-first, tail-frame handoff, voice anchoring, FFmpeg loudnorm concat), read [`video-continuity.md`](video-continuity.md).
- **Video post-processing**: `pinepix video erase --video <id> --method AUTO --no-wait --output json`, `pinepix video enhance --video <id> --target 1080p --no-wait --output json`, `pinepix video trim --video <id> --start-ms 1000 --end-ms 6000 --output json`, `pinepix video reframe --video <id> --aspect-ratio 9:16 --no-wait --output json`
- **Text to speech (no video needed)**: pick a voice and model with `pinepix voice tts-catalog --output json`, quote with `pinepix voice tts-quote --text-file ./script.txt --voice-id <id> --output json`, then run `pinepix voice tts --text-file ./script.txt --voice-id <id> --language en --output json`. If the quote returns `performanceTagsStripped: true`, tags such as `[laughs]` are ignored by that model.
- **Reference audio roles**: tag what each audio is for with `pinepix video run --prompt "..." --ref-audio <assetId>=BGM --output json` (`VOICE_CLONE`, `VOCAL`, `BGM`, `SFX`).
- **Voice preflight, condense & dubbing**: check speech-rate fit with `pinepix voice preflight --video <id> --language en --srt-file ./script.srt --output json` (and shorten overflowing lines via `pinepix voice condense`), list voices via `pinepix voice list --output json`, then submit `pinepix voice dub --video <videoAssetId> --language en --voice-id <id> --srt-file ./script.srt --no-wait --output json`.
- **Voice replacement**: list preset voices via `pinepix voice replace-voices --language zh --output json`, then run `pinepix voice replace --video <videoAssetId> --voice-id <id> --provider TENCENT_MPS --src-lang zh --no-wait --output json`.
- **Personal asset library**: `pinepix media list --kind VIDEO --output json` (narrow with `--source-job-type AUDIO_TTS` or `--background`), `pinepix media get <assetId> --output json`, `pinepix media promote <tempAssetId> --output json` (save temporary staged/draft asset permanently), `pinepix media delete <assetId> --yes --output json`.

## E-Commerce Vertical Workflows (See Also `pinepix-commerce` Skill)

- **Product & character libraries**: `pinepix product list|get|create|selling-points|build-facts|confirm-facts` and `pinepix character list|get|create|voices`.
- **Viral-video remake, step by step**: `pinepix remake step create`, then `analyze`, `script`, `quote`, `storyboard` (optional), `video` per segment, and `deliver`. Paid steps take `--credit-ceiling`. Follow the order and checks in `pinepix-commerce`.
- **Viral-video remake, managed**: `pinepix remake quote`, then the user starts it in the Pine Pix web app (starting, resuming, and assigning people are not available to the CLI). Track with `pinepix remake list|status --output json`.
- **Fast / multi-speaker video translation**: `pinepix translate quote --video <vidId> --burn-subtitle --output json` -> `pinepix translate run --video <vidId> --target-lang en --burn-subtitle --no-wait --output json` (or `pinepix translate multi create|confirm|reopen|cancel|resume`). Download subtitles/audio tracks via `pinepix translate download <id> [--multi] --type subtitle|audio --out <path> --output json`.
- **E-commerce PDP planning**: `pinepix pdp plan --product-id <prodId> --output json` (or `--product-name` + `--product-image`), followed by `pinepix pdp generate --plan-id <id> --resolution 2K --credit-ceiling <n> --output json`. If `--no-wait` or exit `20` returns an `AsyncAiTask` ID, resume with `pinepix ai-task watch <taskId> --output json`.
- **Multi-step billing attribution**: pass `--task remake:2026-12-21/u-1` (or `PINEPIX_TASK`) on each mutating command, then `pinepix task billing remake:2026-12-21/u-1 --output json`. Add `--task-credit-budget <n>` (or `PINEPIX_TASK_CREDIT_BUDGET`) to cap the total credits of all jobs under that key.

## FlowCanvas Zero-Credit Storyboard Drafts, Bidirectional Sync & Team Space

- **Draft-First Human-in-the-Loop (`canvas draft`, 0 credits)**: lay out declarative storyboard groups and `video` / `image` / `text` draft cards onto a FlowCanvas without spending any generation credits, then hand the returned `canvas_url` to the user to review, tweak, and click generate on the web.
  - Supports `--input <path>` or `--input -` (stdin, up to 4 MiB), optional `--idempotency-key <key>` (when omitted, derived deterministically from `projectId` + normalized input; any failure returns `error.details.idempotencyKey`, plus `outcomeUnknown: true` when a PATCH may have landed), automatic non-overlapping right-side grid layout, native `@图片N`/`@Image N` reference node & edge binding, `duration_seconds` in `1–30`, preflight checks against canvas limits (2000 nodes / 4000 edges / 500 unique asset refs, existing + new), and optimistic-lock CAS retry on concurrent edits.
  - **Idempotency scope & conflict rules**: repeating the same key with the same input returns existing IDs (`reused: true`, zero writes) **only before the canvas is saved in the web FlowCanvas UI**—web saves strip `draftKey` / `draftClientId` / `draftHash` metadata, so re-running after a web save creates a new set of nodes. Reusing a key with different input exits `2` (`IDEMPOTENCY_KEY_REUSED`); if some previously created nodes were deleted on the canvas, reuse reports `.data.missing_client_ids`.
  - **Node `title` visibility**: group `title` renders as the group label and `text` node `title` is prepended to the text body, whereas `video`/`image` node `data.title` is not currently rendered by the web FlowCanvas UI—put human-visible shot titles in group `title` or `text` cards when needed.
  ```bash
  pinepix canvas draft <projectId> --input - --idempotency-key ep1-draft-v1 --output json <<'EOF'
  {
    "groups": [
      {
        "client_id": "ep1_shots",
        "title": "Episode 1 Storyboard Draft",
        "nodes": [
          {
            "client_id": "shot_1",
            "type": "video",
            "title": "Shot 1 · Alley Approach",
            "prompt": "Reference @Image 1 and @Image 2, slow dolly in under wet neon glow",
            "aspect_ratio": "16:9",
            "duration_seconds": 5,
            "references": ["190000000000000001", "190000000000000002"]
          }
        ]
      }
    ]
  }
  EOF
  ```
- **Canvas copy**: `pinepix canvas clone <projectId> --name "..." --output json`. If the result is unknown, check `pinepix canvas list` before retrying, because each call creates another copy.
- **Canvas pull / push**: `pinepix canvas sync <projectId> --mode pull --file ./canvas.json --output json` and `pinepix canvas sync <projectId> --mode push --file ./canvas.json --output json` (uses optimistic lock `version` and archives previous local snapshots into `old/`).
- **Team space**: `pinepix space info --output json`, `pinepix space folders --output json`, `pinepix space assets --output json`.

## Local JSON Drama Workspace & Shot Production (See Also `pinepix-drama` Skill)

Register script, create remote project, generate bible/script/storyboard, sync locally, produce shots, and export:

```bash
pinepix drama init --dir ./my-drama --title "星海回响" --output json
pinepix drama source-register --file ./my-drama/story/raw.md --output json
pinepix drama create --title "星海回响" --kind STORY --source-type SCRIPT --source-file-id <sourceFileId> --output json
pinepix drama generate bible <projectId> --no-wait --output json
pinepix drama diff <projectId> --dir ./my-drama --pull --output json
pinepix drama push <projectId> --dir ./my-drama --dry-run --output json
pinepix drama shot image <projectId> --episode 1 --subject S01 --prompt "..." --credit-ceiling <n> --no-wait --output json
```
