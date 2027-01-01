---
name: pinepix-drama
description: >-
  Manage multi-episode AI drama and comic-drama workspaces using local Markdown
  and JSON files as source of truth synced with Pine Pix (/v1/drama): scaffold
  workspaces, register scripts, diff and push bible/script/storyboard edits,
  produce shots with per-step billing, and export finished episodes.
---

# Pine Pix Drama Workspace Skill

Use this skill for multi-episode drama / comic-drama production with `pinepix drama` (`--output json` always).

## Local Source-of-Truth Layout

Scaffold a workspace with `pinepix drama init --dir ./my-drama --title "My Drama" --output json`:

- `story/`: source scripts and synced `episode-XX.json` scripts
- `cast/`: synced `bible.json` (worldview, character anchors, visual rules)
- `shots/`: synced `episode-XX.json` storyboards and shot lists
- `out/`: rendered media outputs
- `old/`: automatic timestamped archive of previous snapshots (never silently overwritten)

## Standard Drama End-to-End Loop

1. **Register local script source and create the remote project**:
   ```bash
   pinepix drama source-register --file ./my-drama/story/raw.md --output json
   pinepix drama create --title "My Drama" --kind STORY --source-type SCRIPT \
     --source-file-id <sourceFileId> --output json
   ```
   (Use `--source-type IDEA --source-text "..."` if starting from an outline without registering a script file.)
2. **Generate planning artifacts remotely (or skip if editing existing ones)**:
   ```bash
   pinepix drama generate bible <projectId> --no-wait --output json
   pinepix drama generate script <projectId> --episode 1 --no-wait --output json
   pinepix drama generate storyboard <projectId> --episode 1 --no-wait --output json
   ```
   Follow each `jobId` with `pinepix job watch <jobId> --output json`.
   Add an episode with `pinepix drama episode add <projectId> --output json`. If the result is unknown (network error or timeout), check `pinepix drama shots <projectId>` before retrying, because each call adds another episode. Only the last episode can be deleted: `pinepix drama episode delete <projectId> --episode <n> --yes --output json`, after the user agrees.
3. **Pull or diff remote JSON snapshots locally**:
   ```bash
   pinepix drama diff <projectId> --dir ./my-drama --pull --output json
   ```
   Review and edit `cast/bible.json`, `story/episode-XX.json`, and `shots/episode-XX.json`. Remote `EpisodeView` identifies episodes via `number` and does not carry a separate episode version; all three snapshots share the project-level optimistic-lock `version` from `GET /v1/drama/projects/{id}` (incremented on every bible/script/storyboard `PUT`) and preserve `locations[].multiViewImageAssetId`, `storyboard.spatialBibles`, and per-shot `entryState` / `exitCue` / `foregroundAnchor` / `audioBridge` / `preferredSceneView`. When any of those continuity fields are present, `drama diff` summarizes their counts in `.data.continuitySummary`. Re-run `drama diff --pull` if remote edits advance the project version.
4. **Push reviewed local JSON edits back with optimistic locking**:
   - Preview first with `--dry-run` (check `.data.skipped` for any file missing `version`):
     ```bash
     pinepix drama push <projectId> --dir ./my-drama --dry-run --output json
     pinepix drama push <projectId> --dir ./my-drama --output json
     ```
5. **Control spending per step**: every `drama generate`, `drama shot`, and `drama compose` job is billed on its own; there is no phase budget to confirm first.
   - Quote planning steps first with `pinepix drama quote <projectId> --step script,storyboard --episode 1 --output json`.
   - Quote shot or compose jobs by running the submit command with `--dry-run`, wrapping its `.data.payload` under the job type, and passing the array: `pinepix drama quote <projectId> --jobs '[{"image":{...}},{"video":{...}}]' --output json`. Show the user `.data.totalCredits`.
   - A quoted item with `existingJobId` matched an earlier job by `cacheKey` and costs 0. If its `existingJobStatus` is `FAILED` or `CANCELLED`, use a new `cacheKey` to generate again.
   - Pass `--credit-ceiling <n>` once the user has approved an amount for that job.
   - On exit `10`, show `error.details` to the user, then retry the same command with the approved `--credit-ceiling` and the returned `--idempotency-key`.
6. **Produce shot assets (character sheets, `2×2` scene multiview, image, TTS, video, lipsync, transcribe)**:
   For multi-shot continuity rules (60/40 casting sheets, 5-point empty locations, `2×2` `L01:multiview`, 180° SpatialBible + Cut Bridge, 1 shot = 1 clip = 1 speaker, keyframe-first before video, serial tail-frame handoff, voice `--ref-audio` anchoring, `<= 3` ref images, and FFmpeg loudnorm concat when assembling locally), follow `references/video-continuity.md` in the `pinepix` skill. If the user prefers to inspect shots visually before spending video credits, lay out zero-credit draft cards on a FlowCanvas via `pinepix canvas draft <canvasProjectId> --input ./storyboard-draft.json --idempotency-key <key> --output json` (note: `canvas draft` idempotency holds only before the user saves the canvas in the web UI). Always inspect `drama shot video-spec` first so per-shot isolated character/scene/audio references are reused consistently.
   ```bash
   # Project-level casting sheet (60/40 seamless split), face closeup (auto-targets C01:face), & 2x2 scene multi-view (omit --episode)
   pinepix drama shot image <projectId> --subject C01 --character-layout dual_panel_60_40 --prompt "..." --no-wait --output json
   pinepix drama shot image <projectId> --subject C01 --character-layout closeup_face --prompt "..." --no-wait --output json
   pinepix drama shot image <projectId> --subject L01 --scene-multiview --prompt "2x2 four-view reference sheet ..." --no-wait --output json

   pinepix drama shots <projectId> --episode 1 --output json
   pinepix drama shot video-spec <projectId> --episode 1 --shot S01 --output json
   pinepix drama shot image <projectId> --episode 1 --subject S01 --prompt "..." --no-wait --output json
   pinepix drama shot tts <projectId> --episode 1 --subject S01-l1 --text "..." --voice-id <v> --no-wait --output json
   pinepix drama shot video <projectId> --episode 1 --subject S01 --prompt "..." --duration 5 \
     --ref <sceneImgId> --ref-character <charImgId> --no-wait --output json
   pinepix drama shot lipsync <projectId> --episode 1 --subject S01 --video <vidId> --audio <audId> --duration 4.5 --no-wait --output json
   pinepix drama shot transcribe <projectId> --episode 1 --subject S01 --video <vidId> --duration 5 --no-wait --output json
   ```
7. **Compose episode MP4 or export Jianying Pro / CapCut draft**:
   Write `ExportClip` array JSON to a file (fields: `videoAssetId`, optional `audioAssetId`, `durationSeconds`, `offsetSeconds`, `dialogue`, `nativeAudio`, `subtitleSegments: [{startSeconds, endSeconds, text}]`) and run:
   ```bash
   pinepix drama compose <projectId> --episode 1 --clips-file ./my-drama/out/ep01-clips.json \
     --credit-ceiling <n> --no-wait --output json
   pinepix drama export-jianying <projectId> --episode 1 --target jianying --output json
   ```
   Follow up with `pinepix job watch <jobId> --output json` and `pinepix job download <jobId> --out ./my-drama/out/ep01.mp4 --output json`.
