#!/usr/bin/env bash
set -euo pipefail

REPO="${PINEPIX_CLI_REPO:-pinepix-ai/pinepix-cli}"
CDN_BASE_URL="${PINEPIX_CDN_BASE_URL:-https://statics.pinepixai.com/cli}"
SOURCE="${PINEPIX_CLI_SOURCE:-cdn}"
SOURCE_EXPLICIT=0
VERSION="${PINEPIX_CLI_VERSION:-latest}"
INSTALL_DIR="${PINEPIX_INSTALL_DIR:-$HOME/.local/bin}"
BASE_URL="${PINEPIX_DOWNLOAD_BASE_URL:-}"
INSTALL_SKILLS=1

usage() {
  cat <<'EOF'
Usage: install.sh [options]

Options:
  --version <vX.Y.Z|latest>  Release version to install (default: latest)
  --install-dir <path>       Target binary directory (default: ~/.local/bin)
  --source <cdn|github>      Download source: official CDN or GitHub Releases (default: cdn)
  --repo <owner/repo>        GitHub repository when using --source github (default: pinepix-ai/pinepix-cli)
  --base-url <url>           Override release download base URL directly
  --no-skills                Install only the pinepix binary without linking skills
  -h, --help                 Show this help message
EOF
}

require_arg() {
  if [ "$#" -lt 2 ] || [ -z "${2:-}" ]; then
    echo "Option $1 requires a value." >&2
    usage >&2
    exit 2
  fi
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      require_arg "$@"
      VERSION="$2"
      shift 2
      ;;
    --install-dir)
      require_arg "$@"
      INSTALL_DIR="$2"
      shift 2
      ;;
    --source)
      require_arg "$@"
      SOURCE="$2"
      SOURCE_EXPLICIT=1
      shift 2
      ;;
    --repo)
      require_arg "$@"
      REPO="$2"
      if [ "$SOURCE_EXPLICIT" -eq 0 ]; then
        SOURCE="github"
      fi
      shift 2
      ;;
    --base-url)
      require_arg "$@"
      BASE_URL="$2"
      shift 2
      ;;
    --no-skills)
      INSTALL_SKILLS=0
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

detect_os() {
  local uname_s
  uname_s="$(uname -s)"
  case "$uname_s" in
    Darwin) echo "darwin" ;;
    Linux) echo "linux" ;;
    *)
      echo "Unsupported OS: $uname_s (use scripts/install.ps1 on Windows)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  local uname_m
  uname_m="$(uname -m)"
  case "$uname_m" in
    x86_64|amd64) echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *)
      echo "Unsupported architecture: $uname_m" >&2
      exit 1
      ;;
  esac
}

sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    echo "Neither sha256sum nor shasum is available for SHA-256 verification" >&2
    exit 1
  fi
}

detect_host_marker() {
  local codebuddy_host=""
  if [ -n "${CODEBUDDY_HOST:-}" ]; then
    codebuddy_host="$(printf '%s' "${CODEBUDDY_HOST}" | tr '[:upper:]' '[:lower:]')"
  fi
  if [ -n "${CODEX_THREAD_ID:-}" ] || [ -n "${CODEX_SANDBOX:-}" ]; then
    echo "codex"
  elif [ -n "${CLAUDECODE:-}" ] || [ -n "${CLAUDE_CODE_ENTRYPOINT:-}" ]; then
    echo "claude_code"
  elif [ "$codebuddy_host" = "workbuddy-desktop" ] || [ -n "${WORKBUDDY_HOME:-}" ]; then
    echo "workbuddy"
  elif [ -n "${CURSOR_AGENT:-}" ] || [ -n "${CURSOR_TRACE_ID:-}" ]; then
    echo "cursor"
  elif [ -n "${OPENCODE:-}" ]; then
    echo "opencode"
  elif [ -n "${GEMINI_CLI:-}" ]; then
    echo "gemini_cli"
  else
    echo "terminal"
  fi
}

resolve_version() {
  if [ "$VERSION" != "latest" ]; then
    echo "$VERSION"
    return
  fi
  local tag=""
  case "$SOURCE" in
    cdn)
      local latest_url="${CDN_BASE_URL%/}/latest.txt"
      tag="$(curl -fsSL --connect-timeout 10 --max-time 30 "$latest_url" | tr -d '[:space:]')"
      if [ -z "$tag" ]; then
        echo "Failed to resolve latest release tag from ${latest_url}; pass --version vX.Y.Z explicitly." >&2
        exit 1
      fi
      ;;
    github)
      local api_url="https://api.github.com/repos/${REPO}/releases/latest"
      tag="$(curl -fsSL --connect-timeout 10 --max-time 30 "$api_url" | sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
      if [ -z "$tag" ]; then
        echo "Failed to resolve latest release tag from ${api_url}; pass --version vX.Y.Z explicitly." >&2
        exit 1
      fi
      ;;
    *)
      echo "Unsupported --source: ${SOURCE} (expected cdn or github)" >&2
      exit 2
      ;;
  esac
  echo "$tag"
}

OS="$(detect_os)"
ARCH="$(detect_arch)"
HOST_MARKER="$(detect_host_marker)"
TAG="$(resolve_version)"
case "$TAG" in
  v*) ;;
  *) TAG="v${TAG}" ;;
esac
if ! [[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][A-Za-z0-9._-]+)?$ ]]; then
  echo "Invalid release tag: '${TAG}' (expected vX.Y.Z)." >&2
  exit 2
fi
CLEAN_VER="${TAG#v}"

if [ -z "$BASE_URL" ]; then
  if [ "$SOURCE" = "github" ]; then
    BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
  else
    BASE_URL="${CDN_BASE_URL%/}/releases/${TAG}"
  fi
fi
BASE_URL="${BASE_URL%/}"

ARCHIVE_NAME="pinepix_${CLEAN_VER}_${OS}_${ARCH}.tar.gz"
ARCHIVE_URL="${BASE_URL}/${ARCHIVE_NAME}"
CHECKSUMS_URL="${BASE_URL}/checksums.txt"

LOCK_UID="$(id -u)"
LOCK_DIR="${TMPDIR:-/tmp}/pinepix-cli-install-${LOCK_UID}.lock"
LOCK_PID_FILE="${LOCK_DIR}/pid"
LOCK_ACQUIRED=0
WORK_DIR=""
STAGED_BIN=""

cleanup() {
  if [ -n "$STAGED_BIN" ] && [ -f "$STAGED_BIN" ]; then
    rm -f "$STAGED_BIN" 2>/dev/null || true
  fi
  if [ -n "$WORK_DIR" ] && [ -d "$WORK_DIR" ]; then
    rm -rf "$WORK_DIR"
  fi
  if [ "$LOCK_ACQUIRED" -eq 1 ]; then
    rm -f "$LOCK_PID_FILE" 2>/dev/null || true
    rmdir "$LOCK_DIR" 2>/dev/null || true
  fi
}

trap 'cleanup' EXIT

acquire_lock() {
  if mkdir "$LOCK_DIR" 2>/dev/null; then
    printf '%s\n' "$$" > "$LOCK_PID_FILE"
    LOCK_ACQUIRED=1
    return 0
  fi

  local stale=0
  if [ -f "$LOCK_PID_FILE" ]; then
    local old_pid=""
    old_pid="$(tr -d '[:space:]' < "$LOCK_PID_FILE" 2>/dev/null || true)"
    if [[ "$old_pid" =~ ^[0-9]+$ ]] && ! kill -0 "$old_pid" 2>/dev/null; then
      stale=1
    fi
  else
    sleep 1
    if [ -d "$LOCK_DIR" ] && [ ! -f "$LOCK_PID_FILE" ]; then
      stale=1
    fi
  fi

  if [ "$stale" -eq 1 ]; then
    local stale_dir="${LOCK_DIR}.stale.$$"
    if mv "$LOCK_DIR" "$stale_dir" 2>/dev/null; then
      local moved_pid=""
      if [ -f "${stale_dir}/pid" ]; then
        moved_pid="$(tr -d '[:space:]' < "${stale_dir}/pid" 2>/dev/null || true)"
      fi
      if [ -n "$moved_pid" ] && [[ "$moved_pid" =~ ^[0-9]+$ ]] && kill -0 "$moved_pid" 2>/dev/null; then
        mv "$stale_dir" "$LOCK_DIR" 2>/dev/null || true
        echo "Another pinepix installation appears to be running (lock: ${LOCK_DIR})." >&2
        exit 1
      fi
      rm -rf "$stale_dir" 2>/dev/null || true
      if mkdir "$LOCK_DIR" 2>/dev/null; then
        printf '%s\n' "$$" > "$LOCK_PID_FILE"
        LOCK_ACQUIRED=1
        return 0
      fi
    fi
  fi

  echo "Another pinepix installation appears to be running (lock: ${LOCK_DIR})." >&2
  exit 1
}

acquire_lock

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/pinepix-install.XXXXXX")"

echo "Downloading ${ARCHIVE_NAME} (${OS}/${ARCH}, host=${HOST_MARKER}, source=${SOURCE})..." >&2
curl -fsSL --connect-timeout 10 --max-time 120 "$ARCHIVE_URL" -o "${WORK_DIR}/${ARCHIVE_NAME}"
curl -fsSL --connect-timeout 10 --max-time 30 "$CHECKSUMS_URL" -o "${WORK_DIR}/checksums.txt"

EXPECTED_SHA="$(awk -v f="$ARCHIVE_NAME" '$2 == f || $2 == ("*" f) { print $1; exit }' "${WORK_DIR}/checksums.txt")"
if [ -z "$EXPECTED_SHA" ]; then
  echo "Missing SHA-256 entry for ${ARCHIVE_NAME} in checksums.txt" >&2
  exit 1
fi

ACTUAL_SHA="$(sha256_file "${WORK_DIR}/${ARCHIVE_NAME}")"
if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
  echo "SHA-256 verification failed for ${ARCHIVE_NAME}!" >&2
  echo "  expected: ${EXPECTED_SHA}" >&2
  echo "  actual:   ${ACTUAL_SHA}" >&2
  exit 1
fi
echo "Verified SHA-256 checksum (${ACTUAL_SHA})." >&2

tar -xzf "${WORK_DIR}/${ARCHIVE_NAME}" -C "${WORK_DIR}"
if [ ! -f "${WORK_DIR}/pinepix" ]; then
  echo "Archive did not contain expected pinepix binary." >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"
STAGED_BIN="$(mktemp "${INSTALL_DIR}/.pinepix-install.XXXXXX")"
cp "${WORK_DIR}/pinepix" "$STAGED_BIN"
chmod 0755 "$STAGED_BIN"
PINEPIX_NO_UPDATE_CHECK=1 "$STAGED_BIN" version --output json >/dev/null
mv -f "$STAGED_BIN" "${INSTALL_DIR}/pinepix"
STAGED_BIN=""

link_skill() {
  local src_dir="$1"
  local target_parent="$2"
  local skill_name="$3"
  mkdir -p "$target_parent"
  ln -sfn "$src_dir" "${target_parent}/${skill_name}"
}

if [ "$INSTALL_SKILLS" -eq 1 ] && [ -d "${WORK_DIR}/skills" ]; then
  SKILL_STORE_ROOT="$HOME/.local/share/pinepix/skills"
  mkdir -p "$SKILL_STORE_ROOT"
  for skill_src in "${WORK_DIR}/skills"/*; do
    [ -d "$skill_src" ] || continue
    [ -f "${skill_src}/SKILL.md" ] || continue
    skill_name="$(basename "$skill_src")"
    skill_dst="${SKILL_STORE_ROOT}/${skill_name}"
    rm -rf "$skill_dst"
    cp -R "$skill_src" "$skill_dst"

    # Canonical open-skills location
    link_skill "$skill_dst" "$HOME/.agents/skills" "$skill_name"

    # Link into detected or existing agent host skill directories
    for host_dir in \
      "$HOME/.codex" \
      "$HOME/.claude" \
      "$HOME/.workbuddy" \
      "$HOME/.cursor" \
      "$HOME/.trae" \
      "$HOME/.codeium/windsurf" \
      "$HOME/.copilot" \
      "$HOME/.config/opencode" \
      "$HOME/.gemini"; do
      if [ -d "$host_dir" ]; then
        link_skill "$skill_dst" "${host_dir}/skills" "$skill_name"
      fi
    done

    case "$HOST_MARKER" in
      codex)       link_skill "$skill_dst" "$HOME/.codex/skills" "$skill_name" ;;
      claude_code) link_skill "$skill_dst" "$HOME/.claude/skills" "$skill_name" ;;
      workbuddy)   link_skill "$skill_dst" "$HOME/.workbuddy/skills" "$skill_name" ;;
      cursor)      link_skill "$skill_dst" "$HOME/.cursor/skills" "$skill_name" ;;
      opencode)    link_skill "$skill_dst" "$HOME/.config/opencode/skills" "$skill_name" ;;
      gemini_cli)  link_skill "$skill_dst" "$HOME/.gemini/skills" "$skill_name" ;;
    esac
  done
  echo "Linked Pine Pix skills from ${SKILL_STORE_ROOT}." >&2
fi

echo "Installed pinepix ${TAG} to ${INSTALL_DIR}/pinepix" >&2
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *) echo "Add ${INSTALL_DIR} to your PATH to invoke 'pinepix' directly." >&2 ;;
esac
if ! command -v ffmpeg >/dev/null 2>&1 || ! command -v ffprobe >/dev/null 2>&1; then
  if [ "$OS" = "darwin" ]; then
    echo "Optional: install ffmpeg ('brew install ffmpeg') for local multi-shot tail-frame extraction and loudness-normalized video concat." >&2
  else
    echo "Optional: install ffmpeg (e.g. 'sudo apt install ffmpeg' or 'sudo dnf install ffmpeg') for local multi-shot tail-frame extraction and loudness-normalized video concat." >&2
  fi
fi
