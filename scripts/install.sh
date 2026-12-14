#!/usr/bin/env bash
set -euo pipefail

REPO="${PINEPIX_CLI_REPO:-pinepix-ai/pinepix-cli}"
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
  --repo <owner/repo>        GitHub repository (default: pinepix-ai/pinepix-cli)
  --base-url <url>           Override release download base URL
  --no-skills                Install only the pinepix binary without linking skills
  -h, --help                 Show this help message
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      VERSION="$2"
      shift 2
      ;;
    --install-dir)
      INSTALL_DIR="$2"
      shift 2
      ;;
    --repo)
      REPO="$2"
      shift 2
      ;;
    --base-url)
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
  if [ -n "${CODEX_THREAD_ID:-}" ] || [ -n "${CODEX_SANDBOX:-}" ]; then
    echo "codex"
  elif [ -n "${CLAUDECODE:-}" ] || [ -n "${CLAUDE_CODE_ENTRYPOINT:-}" ]; then
    echo "claude_code"
  elif [ "${CODEBUDDY_HOST:-}" = "workbuddy-desktop" ] || [ -n "${WORKBUDDY_HOME:-}" ]; then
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
  local api_url="https://api.github.com/repos/${REPO}/releases/latest"
  local tag
  tag="$(curl -fsSL "$api_url" | sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  if [ -z "$tag" ]; then
    echo "Failed to resolve latest release tag from ${api_url}; pass --version vX.Y.Z explicitly." >&2
    exit 1
  fi
  echo "$tag"
}

OS="$(detect_os)"
ARCH="$(detect_arch)"
HOST_MARKER="$(detect_host_marker)"
TAG="$(resolve_version)"
CLEAN_VER="${TAG#v}"

if [ -z "$BASE_URL" ]; then
  BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
fi

ARCHIVE_NAME="pinepix_${CLEAN_VER}_${OS}_${ARCH}.tar.gz"
ARCHIVE_URL="${BASE_URL}/${ARCHIVE_NAME}"
CHECKSUMS_URL="${BASE_URL}/checksums.txt"

LOCK_DIR="${TMPDIR:-/tmp}/pinepix-cli-install.lock"
WORK_DIR=""
BACKUP_BIN=""

cleanup() {
  if [ -n "$WORK_DIR" ] && [ -d "$WORK_DIR" ]; then
    rm -rf "$WORK_DIR"
  fi
  rmdir "$LOCK_DIR" 2>/dev/null || true
}

rollback() {
  if [ -n "$BACKUP_BIN" ] && [ -f "$BACKUP_BIN" ]; then
    mv -f "$BACKUP_BIN" "${INSTALL_DIR}/pinepix" || true
    echo "Rolled back to previous pinepix binary." >&2
  fi
}

trap 'rollback; cleanup' ERR
trap 'cleanup' EXIT

if ! mkdir "$LOCK_DIR" 2>/dev/null; then
  echo "Another pinepix installation appears to be running (lock: ${LOCK_DIR})." >&2
  exit 1
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/pinepix-install.XXXXXX")"

echo "Downloading ${ARCHIVE_NAME} (${OS}/${ARCH}, host=${HOST_MARKER})..." >&2
curl -fsSL "$ARCHIVE_URL" -o "${WORK_DIR}/${ARCHIVE_NAME}"
curl -fsSL "$CHECKSUMS_URL" -o "${WORK_DIR}/checksums.txt"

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
chmod 0755 "${WORK_DIR}/pinepix"

mkdir -p "$INSTALL_DIR"
if [ -f "${INSTALL_DIR}/pinepix" ]; then
  BACKUP_BIN="${WORK_DIR}/pinepix.backup"
  cp -p "${INSTALL_DIR}/pinepix" "$BACKUP_BIN"
fi

mv -f "${WORK_DIR}/pinepix" "${INSTALL_DIR}/pinepix"
"${INSTALL_DIR}/pinepix" version --output json >/dev/null
BACKUP_BIN=""

link_skill() {
  local src_dir="$1"
  local target_parent="$2"
  mkdir -p "$target_parent"
  ln -sfn "$src_dir" "${target_parent}/pinepix"
}

if [ "$INSTALL_SKILLS" -eq 1 ] && [ -d "${WORK_DIR}/skills/pinepix" ]; then
  SKILL_STORE="$HOME/.local/share/pinepix/skills/pinepix"
  mkdir -p "$(dirname "$SKILL_STORE")"
  rm -rf "$SKILL_STORE"
  cp -R "${WORK_DIR}/skills/pinepix" "$SKILL_STORE"

  # Canonical open-skills location
  link_skill "$SKILL_STORE" "$HOME/.agents/skills"

  # Link into detected or existing agent host skill directories
  for host_dir in "$HOME/.codex" "$HOME/.claude" "$HOME/.workbuddy"; do
    if [ -d "$host_dir" ]; then
      link_skill "$SKILL_STORE" "${host_dir}/skills"
    fi
  done

  case "$HOST_MARKER" in
    codex)       link_skill "$SKILL_STORE" "$HOME/.codex/skills" ;;
    claude_code) link_skill "$SKILL_STORE" "$HOME/.claude/skills" ;;
    workbuddy)   link_skill "$SKILL_STORE" "$HOME/.workbuddy/skills" ;;
  esac
  echo "Linked pinepix skill from ${SKILL_STORE}." >&2
fi

echo "Installed pinepix ${TAG} to ${INSTALL_DIR}/pinepix" >&2
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *) echo "Add ${INSTALL_DIR} to your PATH to invoke 'pinepix' directly." >&2 ;;
esac
