---
name: pinepix-drama
description: >-
  Manage multi-episode AI drama and comic-drama workspaces using local Markdown
  and JSON files as source of truth synced with Pine Pix (/v1/drama): scaffold
  workspaces, register scripts, diff and push bible/script/storyboard edits,
  confirm phase budgets, and export finished episodes.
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

## Standard Drama Sync Loop

1. **Register local script source** (if starting a new project):
   ```bash
   pinepix drama source-register --file ./my-drama/story/raw.md --output json
   ```
2. **Pull or diff remote project state**:
   ```bash
   pinepix drama diff <projectId> --dir ./my-drama --pull --output json
   ```
   Review changes locally in `cast/bible.json`, `story/episode-XX.json`, and `shots/episode-XX.json`.
3. **Push reviewed local edits back with optimistic locking**:
   - First preview with `--dry-run`:
     ```bash
     pinepix drama push <projectId> --dir ./my-drama --dry-run --output json
     ```
   - Apply push:
     ```bash
     pinepix drama push <projectId> --dir ./my-drama --output json
     ```
4. **Control spending via explicit Drama Budgets**:
   ```bash
   pinepix drama budget quote <projectId> --phase PILOT --episodes 1 --output json
   pinepix drama budget confirm <projectId> <budgetId> --credit-ceiling <n> --output json
   ```
   Never confirm a budget without showing the quoted credit ceiling to the user when exit `10` is returned.
5. **Inspect shots and export episode**:
   ```bash
   pinepix drama shots <projectId> --episode 1 --output json
   pinepix drama compose <projectId> --episode 1 --clips '[...]' --credit-ceiling <n> --no-wait --output json
   ```
   Follow up with `pinepix job watch <jobId> --output json` and `pinepix job download <jobId> --out ./my-drama/out/ep01.mp4 --output json`.
