# PinePix Creative Workflows Reference

## Image & Video Generation (With Local References)

```bash
# 1. Stage local reference files
pinepix media stage ./product.png ./style-ref.jpg --output json --jq '.data.staged[].stagingId'

# 2. Estimate (compare standard vs slow channel)
pinepix estimate --type video --model seedance-2.0 --channel slow --inputs '{"duration":5,"aspectRatio":"9:16"}' --output json

# 3. Submit without blocking long shell timeouts
pinepix video run \
  --prompt "Smooth macro orbit around amber glass bottle under warm studio rim light" \
  --channel slow \
  --first-frame stg_abc123 \
  --credit-ceiling 80 \
  --no-wait \
  --output json

# 4. Watch until completion (resume with same jobId on exit 20)
pinepix job watch job_xyz789 --timeout 10m --output json

# 5. Atomic download with non-empty SHA-256 verification
pinepix job download job_xyz789 --out ./out/clip-01.mp4 --output json
```

## E-Commerce Vertical Workflows

- **Viral-video remake**: stage reference video + product images, then run `pinepix remake run --ref-video <stg> --product-image <stg1>,<stg2> --mode managed --no-wait --output json`.
- **Multi-speaker video translation & lip-sync**: `pinepix translate run --video <stg> --target-lang en --lip-sync --no-wait --output json`.
- **E-commerce PDP planning**: `pinepix pdp plan --product-image <stg1>,<stg2> --brief "<selling points>" --output json`, followed by `pinepix pdp generate --plan-id <id> --no-wait --output json`.

## Local Markdown Drama Workspace

Initialize a clean local directory where Markdown files remain the source of truth and regenerated outputs archive previous versions into `old/`:

```bash
pinepix drama init --dir ./my-drama --title "星海回响" --output json
```
