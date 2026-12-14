# PinePix Creative Workflows Reference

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

# 5. Atomic download with non-empty SHA-256 verification (pass --asset-id for multi-asset jobs)
pinepix job download 190000000000000999 --out ./out/clip-01.mp4 --output json
```

## Image Generation, Editing & Dubbing

- **Image generation**: `pinepix image run --prompt "..." --resolution 2K --aspect-ratio 3:4 --count 2 --ref <assetId> --output json`
- **Image edit / outpaint / remove-bg**: `pinepix image edit --source <assetId> --prompt "..." [--mask <maskAssetId>] --output json`, `pinepix image outpaint --source <assetId> --aspect-ratio 16:9 --output json`, `pinepix image remove-bg --source <assetId> --output json`
- **Voice dubbing**: list voices via `pinepix voice list --output json`, then submit with `pinepix voice dub --video <videoAssetId> --voice-id <id> --text "..." --no-wait --output json` (`voice tts` remains available as a compatibility alias).

## E-Commerce Vertical Workflows

- **Viral-video remake**: stage reference video + product images, then run `pinepix remake run --ref-video <stg> --product-image <stg1>,<stg2> --mode managed --no-wait --output json`.
- **Multi-speaker video translation & lip-sync**: `pinepix translate run --video <stg> --target-lang en --lip-sync --no-wait --output json`.
- **E-commerce PDP planning**: `pinepix pdp plan --product-image <stg1>,<stg2> --brief "<selling points>" --output json`, followed by `pinepix pdp generate --plan-id <id> --no-wait --output json`.

## Local Markdown Drama Workspace

Initialize a clean local directory where Markdown files remain the source of truth and regenerated outputs archive previous versions into `old/`:

```bash
pinepix drama init --dir ./my-drama --title "星海回响" --output json
```
