# Multi-Shot Video Continuity Guide

Follow this playbook whenever generating **2 or more shots** that must cut together as a continuous scene, short drama, or narrative clip with `pinepix video run` (or `pinepix drama shot video`).

## 1. Lock Visual Style & Master Frame Before Batching

1. **Confirm the visual brief first**: complete the visual brief gate from the `pinepix` skill (visual style, aspect ratio, and per-character voice strategy) before generating any keyframes or clips. When a virtual/cartoon IP or mascot appears with humans and the user chooses **live-action with a CG character**, state real-world photography cues for the humans and set (natural skin texture, real camera optics and lighting) while isolating the stylized/3D material to the IP character alone—otherwise cartoon reference images pull the entire frame toward anime.
2. **Get a look-dev sign-off before batching**: generate **1 Master Frame** (or the opening cast/scene keyframe) first, share the local file path with the user, and wait for explicit approval of the visual style and character look before deriving the remaining keyframes or batch-submitting `video run`.

## 2. Know the Real API Mode Split (Frames vs References)

Pine Pix enforces two mutually exclusive video-generation modes across all models:

- **References mode (`--ref`, `--ref-video`, `--ref-audio`)**: the default workhorse for multi-shot continuity. Pass a generated storyboard keyframe or previous tail frame as the **first `--ref`** (`@Image 1` / `@图片1`), alongside up to 2 extra character/prop `--ref` images, optional `--ref-video` for scene lighting/motion texture, and `--ref-audio <id>=VOICE_CLONE` for voice consistency.
- **Frames mode (`--first-frame`, `--last-frame`)**: strictly for clean start-to-end visual transitions without extra references. **Cannot be combined with `--ref`, `--ref-video`, or `--ref-audio`**. Seedance models require **both** `--first-frame` and `--last-frame`; single `--first-frame` is only supported by HappyWan.

> When passing `--ref-audio`, include at least one `--ref` image or `--ref-video` so upstream providers that reject audio-only requests accept the payload.

## 3. Choose the Right Handoff Mode Per Cut

Do not blindly feed the previous clip's tail frame into every next shot—forcing a tail frame across an angle change causes warped motion. Route every cut by shot relationship:

| Cut Type | When to Use | Exact Orchestration | Parallelism |
| :--- | :--- | :--- | :--- |
| **Mode A: Keyframe-First References** (default, ~70% of shots) | Same scene, new angle / shot-reverse-shot / framing jump | 1. Generate one **Master Frame** (`image run`) locking the confirmed visual style and 180° axis (who stands left/right, landmark direction, lighting/color temperature), and confirm the look with the user. 2. Derive each shot's opening keyframe via `image edit` / `image run` from the Master Frame. 3. Review all keyframes for style, axis & prop consistency, then call `video run` with the shot keyframe as **first `--ref`** (`@Image 1` anchors opening composition) + `<= 2` extra `--ref` + speaker `--ref-audio`. | Keyframes sequential/reviewed; videos **fully parallel** |
| **Mode B: Serial Tail-Frame Handoff** | Continuous physical/prop state change on the same beat (kneeling → standing, empty hand → raising prop, gesture continuation) | Wait for shot N to finish → extract the **2nd-to-last or 3rd-to-last clear frame** via `ffmpeg` → `pinepix media stage tail.png`. If the next shot has dialogue or needs character/prop refs, pass `tail.png` as **first `--ref`** (prompt: continue directly from `@Image 1`) + speaker `--ref-audio`. If it is a pure silent visual transition, `image edit` `tail.png` into the exact end pose and run Frames mode (`--first-frame <tailId> --last-frame <endId>`, no `--ref*`). | **Strictly serial** across the handoff |
| **Mode C: Voice & Atmosphere Lock** | Every dialogue shot (voice) and same-scene reverse shots (ambient motion/lighting) | Create or extract one clean **3–5s voice sample per speaking character** (`pinepix voice tts` or extracted from shot 1) and `media stage` once. Pass `--ref-audio <voiceId>=VOICE_CLONE` on every shot where that character speaks. Optionally pass the scene's anchor video as `--ref-video` on follow-up reverse angles alongside their Mode A keyframe `--ref`. | Parallel after anchor shot finishes |
| **Mode D: Flashback / Location Isolation** | Cross-time or cross-location cuts (e.g., dusk gate → sunny courtyard) | Omit previous tail frames and previous `--ref-video` so dusk color cast does not bleed into daylight. Bridge with a **Match Cut** on a shared prop (generate the new scene's opening keyframe around the same prop angle) plus a 0.25s audio bridge or breath beat in `ffmpeg`. | **Fully parallel** across scenes |

## 4. Pre-Production Visual Anchors & Spatial Continuity (Server #898 / #899 Alignment)

After the user signs off on the visual brief and Master Frame look above, establish consistent casting, stage, and spatial contracts before batch-generating shots so reverse shots and angle jumps never drift:

1. **60/40 seamless character casting sheets (`dual_panel_60_40`, default)**: generate each core character (keep main cast `<= 6`) on a clean light-gray studio backdrop with soft diffused natural light—**left 60%** shoulders-up front portrait locking facial features & hair, **right 40%** front full-body standing pose locking outfit & proportions, hard-stitched with no visible divider line, matte natural skin and authentic fabric texture. In `pinepix drama`, pass `--character-layout dual_panel_60_40` on `pinepix drama shot image <projectId> --subject C01 ...` (project-level character subjects only, omit `--episode`; also supports `three_view`, `single_portrait`, and `closeup_face`, which automatically targets `<characterId>:face` so it never overwrites the main sheet).
2. **5-point stage empty-location shots**: every scene master backdrop (`L01`) must be a 100% photorealistic **empty** location (no characters) anchored across five spatial dimensions: **screen-left anchor**, **center corridor / landmark clearing**, **screen-right anchor**, **overhead light source / canopy**, and **deep background recession**.
3. **`2×2` Scene Multi-View reference sheet (`L01:multiview`)**: once a location's main empty shot exists and the episode uses low-angle, high-angle, wide blocking, or detail close-ups, generate its `2×2` four-view sheet into the isolated `<locationId>:multiview` slot (writes `locations[].multiViewImageAssetId` without overwriting `imageAssetId`; omitting `--ref` lets the server reuse the main empty shot automatically):
   ```bash
   pinepix drama shot image <projectId> --subject L01 --scene-multiview \
     --prompt "2x2 four-view architectural continuity sheet matching the main courtyard: eye-level medium, low-angle upward, close-up material detail, high-angle wide overview" \
     --resolution 2K --aspect-ratio 16:9 --no-wait --output json
   ```
4. **180° SpatialBible + per-shot Cut Bridge**: for every scene in `storyboard.spatialBibles[]`, lock `cameraSide`, `screenLeftAnchor`, `centerLandmark`, `screenRightAnchor`, and `characterPlacements[].{characterId, screenSide, facing, handProps}`. On every shot, fill the 5 continuity bridge fields so `drama diff` / `drama push` and the server's `video-spec` assembler preserve seamless edits:
   - `entryState`: exact opening frame handoff from the previous shot's tail (posture, eyeline, prop position).
   - `exitCue`: match-on-action or hard-cut trigger at the end of the shot.
   - `foregroundAnchor`: foreground occlusion / over-the-shoulder framing element (`""` if none).
   - `audioBridge`: J-cut / L-cut ambient sound or dialogue overlap across the cut (`""` if none).
   - `preferredSceneView`: `main` | `eye_level` | `low_angle` | `detail` | `high_angle` (lets the server auto-route `L01:multiview` when helpful).
5. **Draft-first review on FlowCanvas (0 credits)**: before spending video credits on a full multi-shot batch, push your planned shots and `@图片N`/`@Image N` references as idle draft cards via `pinepix canvas draft <projectId> --input ./storyboard-draft.json --idempotency-key <key> --output json` and share `.data.canvas_url` so the user can review prompts, refs, and grouping in the web canvas first (note: `canvas draft` idempotency applies only before the user saves the canvas in the web UI, and `video`/`image` node `title` is not rendered in the web UI—use group `title` or `text` nodes for visible headings).

## 5. Hard Shot, Prompt & Asset Rules

1. **One shot, one clip, one speaker**: default to **1 continuous camera shot**, **1 visible action arc**, and **at most 1 speaking character** per `video run`. Keep prompts free of multi-cut shot lists (never pack `>= 3` text cuts into one clip—models either flash-cut sub-second shots or collapse them into one awkward take). Split monologues longer than 6 seconds into speaking shot + listener reaction/insert + reverse close-up.
2. **Prevent animal/prop lip-sync bleed**: whenever a non-speaking subject (animal, object, silent bystander) is on screen while off-screen dialogue plays, explicitly state in the prompt that the on-screen subject keeps its mouth closed and still—or generate a silent clip and mix the dialogue audio later in `ffmpeg`.
3. **Stay in the 4–6s sweet spot (respect model floors)**: check model limits via `pinepix model list --type video` (Seedance 2.6 minimum is **4s**, range `4–30s`). Use **4s** for reactions/inserts/punchlines and **5–6s** for standard dialogue/action beats, leaving ~0.3s lead-in and ~0.5s emotional beat at the end. Keep clip durations in the same tier across an episode to minimize backend pipeline switches.
4. **Cap `--ref` images at 3 (hard max 4)**: only pass assets visibly present in *that* shot (keyframe + active characters/props). Stuffing 6–10 cast/world sheets into a single call degrades hybrid or complex designs (e.g., mechanical vehicles reverting to animals, weapons morphing). For complex hybrid assets shown full-body, lock the key detail directly inside the shot's opening keyframe image, or frame medium/close-up to hide drift-prone limbs.
5. **Lock a 180° axis table before rendering**: write down left/right screen placement, facing direction, and background landmark per character for each scene so reverse shots never flip the background behind the wrong character.

## 6. Local FFmpeg Helpers (Tail Frame & Loudnorm Concat)

Different duration tiers on the same video model can return mixed timebases (e.g., `24fps/32kHz` vs `60fps-timebase/44.1kHz`) with **8–16 dB loudness jumps** between clips. Never raw-concat clips with `-c copy` alone.

### Preflight Check & Fallback When FFmpeg Is Missing

Before running any `ffmpeg`/`ffprobe` command below, check availability first:

```bash
command -v ffmpeg ffprobe >/dev/null 2>&1 || echo "MISSING_FFMPEG"
```

If `ffmpeg` or `ffprobe` is missing, **tell the user upfront** instead of letting shell commands fail:
- **Install option (recommended for local multi-shot assembly)**:
  - macOS: `brew install ffmpeg`
  - Windows: `winget install Gyan.FFmpeg`
  - Ubuntu / Debian: `sudo apt update && sudo apt install -y ffmpeg`
  - Fedora / RHEL: `sudo dnf install -y ffmpeg`
- **No-FFmpeg fallback (when the user cannot or prefers not to install it locally)**:
  - **Skip Mode B tail-frame extraction**: switch the cut to **Mode A (Keyframe-First References)**—derive the next shot's opening keyframe via `pinepix image edit` from the previous shot's keyframe and pass it as the first `--ref`.
  - **Skip local concat**: for drama projects, run cloud-side `pinepix drama compose` (server-side FFmpeg normalizes timescale and EBU R128 loudness automatically); for standalone `video run` clips, download the ordered clips into one folder (`shot-01.mp4`, `shot-02.mp4`, ...) and inform the user to assemble them in Jianying Pro / CapCut with loudness normalization enabled.

### Extract a Clear Tail Frame (Mode B Handoff)

Grab the 3rd-to-last frame to avoid trailing motion blur or EOF miss:

```bash
FRAMES=$(ffprobe -v error -select_streams v:0 -count_packets -show_entries stream=nb_read_packets -of csv=p=0 shot-01.mp4)
IDX=$(( FRAMES > 3 ? FRAMES - 3 : 0 ))
ffmpeg -nostdin -v error -y -i shot-01.mp4 -vf "select=eq(n\,${IDX})" -vframes 1 shot-01-tail.png
pinepix media stage shot-01-tail.png --output json
```

### Normalize Specs, Timebase & EBU R128 Loudness Before Concat

Normalize every clip to matching FPS, resolution, timescale, `44.1kHz` stereo, and `-16 LUFS` loudness with `25ms` edge fades before concatenating:

```bash
mkdir -p norm
: > norm/list.txt
for f in shot-*.mp4; do
  base="$(basename "$f")"
  dur=$(ffprobe -v error -show_entries format=duration -of csv=p=0 "$f")
  fade_out=$(awk -v d="$dur" 'BEGIN { v = d - 0.025; printf "%.3f", (v > 0 ? v : 0) }')
  ffmpeg -nostdin -v error -y -i "$f" \
    -vf "fps=24,scale=720:1280:force_original_aspect_ratio=decrease,pad=720:1280:(ow-iw)/2:(oh-ih)/2,setsar=1,format=yuv420p" \
    -af "loudnorm=I=-16:TP=-1.5:LRA=11,afade=t=in:st=0:d=0.025,afade=t=out:st=${fade_out}:d=0.025" \
    -c:v libx264 -preset veryfast -crf 18 -video_track_timescale 12288 \
    -c:a aac -ar 44100 -ac 2 \
    "norm/${base}"
  printf "file '%s'\n" "$base" >> norm/list.txt
done
ffmpeg -nostdin -v error -y -f concat -safe 0 -i norm/list.txt -c copy -movflags +faststart final-episode.mp4
```

*(Adjust `scale=720:1280` / `pad=720:1280` to `1280:720` or `1080:1920` for your target aspect ratio and resolution; for silent clips without an audio track, synthesize stereo silence with `-f lavfi -i anullsrc=channel_layout=stereo:sample_rate=44100 -shortest` and omit `loudnorm`.)*
