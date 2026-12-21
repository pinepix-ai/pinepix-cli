# Pine Pix Creative Workflows Reference

## Image & Video Generation (With Local References)

```bash
# 1. Two-step stage local reference files (stage -> presigned PUT -> confirm -> real assetId)
pinepix media stage ./product.png ./style-ref.jpg --output json --jq '.data.staged[].assetId'

# 2. Estimate (compare normal vs slow channel; --channel standard aliases normal)
pinepix estimate --type video --model seedance-2.0 --channel slow --resolution 1080p --duration 5 --aspect-ratio 9:16 --output json

# 3. Submit without blocking long shell timeouts
pinepix video run \
  --prompt "Smooth macro orbit around amber glass bottle under warm studio rim light" \
  --resolution 1080p \
  --channel slow \
  --first-frame 190000000000000001 \
  --credit-ceiling 80 \
  --no-wait \
  --output json

# 4. Watch until completion (resume with same jobId on exit 20)
pinepix job watch 190000000000000999 --timeout 10m --output json

# 5. Atomic download with non-empty SHA-256 verification (use --all --out-dir for multi-image jobs)
pinepix job download 190000000000000999 --out ./out/clip-01.mp4 --output json
pinepix job download 190000000000000888 --all --out-dir ./out/batch --output json
```

## Image Generation, Editing, Dubbing & Voice Replacement

- **Image generation**: `pinepix image run --prompt "..." --resolution 2K --aspect-ratio 3:4 --count 2 --ref <assetId> --output json`
- **Image edit / outpaint / remove-bg**: `pinepix image edit --source <assetId> --prompt "..." [--mask <maskAssetId>] --output json`, `pinepix image outpaint --source <assetId> --aspect-ratio 16:9 --output json`, `pinepix image remove-bg --source <assetId> --output json`
- **Video reference inputs**: `pinepix video run --prompt "..." --ref <imgId> --ref-video <vidId> --ref-audio <audId> --channel slow --output json`
- **Voice dubbing**: list voices via `pinepix voice list --output json`, then submit with `pinepix voice dub --video <videoAssetId> --language en --voice-id <id> --srt-file ./script.srt --no-wait --output json` (or `--text "..."` auto-wrapped as single-cue SRT).
- **Voice replacement**: list preset voices via `pinepix voice replace-voices --language zh --output json`, then run `pinepix voice replace --video <videoAssetId> --voice-id <id> --provider TENCENT_MPS --src-lang zh --no-wait --output json`.

## E-Commerce Vertical Workflows (See Also `pinepix-commerce` Skill)

- **Managed viral-video remake**: `pinepix remake quote --source-asset <vidId> --output json` -> `pinepix remake run --source-asset <vidId> --product-id <prodId> --language en --country US --credit-ceiling <n> --output json` -> `pinepix remake status <remakeId> --output json`.
- **Fast / multi-speaker video translation**: `pinepix translate quote --video <vidId> --burn-subtitle --output json` -> `pinepix translate run --video <vidId> --target-lang en --burn-subtitle --no-wait --output json` (or `pinepix translate multi create` + `confirm` for multi-speaker review).
- **E-commerce PDP planning**: `pinepix pdp plan --product-name "<name>" --product-image <img1>,<img2> --selling-point "<pt>" --output json` (auto-polls `/v1/ai-tasks/{id}`), followed by `pinepix pdp generate --plan-id <id> --resolution 2K --credit-ceiling <n> --output json` (async `/v1/ai-tasks/{id}`; `--no-wait` returns immediately; `--clean-base` sets `cleanBaseMode`).
- **Multi-step billing attribution**: pass `--task remake:2026-12-21/u-1` (or `PINEPIX_TASK`) on each mutating command, then `pinepix task billing remake:2026-12-21/u-1 --output json`.

## FlowCanvas Bidirectional Sync & Team Space

- **Canvas pull / push**: `pinepix canvas sync <projectId> --mode pull --file ./canvas.json --output json` and `pinepix canvas sync <projectId> --mode push --file ./canvas.json --output json` (uses optimistic lock `version` and archives previous local snapshots into `old/`).
- **Team space**: `pinepix space info --output json`, `pinepix space folders --output json`, `pinepix space assets --output json`.

## Local Markdown/JSON Drama Workspace (See Also `pinepix-drama` Skill)

Initialize, pull/diff, edit locally, push with optimistic locking, confirm phase budgets, and export:

```bash
pinepix drama init --dir ./my-drama --title "星海回响" --output json
pinepix drama diff <projectId> --dir ./my-drama --pull --output json
pinepix drama push <projectId> --dir ./my-drama --dry-run --output json
pinepix drama budget quote <projectId> --phase PILOT --episodes 1 --output json
```
