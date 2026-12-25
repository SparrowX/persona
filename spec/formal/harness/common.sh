#!/bin/bash
# Shared L1 shell helpers for bounded TLA+ anti-vacuity and trace-refinement modules.
#
# Source from a Bash script:
#   . spec/formal/harness/common.sh
#
# Compatible with stock macOS /bin/bash 3.2.57 under `set -euo pipefail`.
# No third-party dependencies, no Bash 4+ constructs, and never auto-installs Java.

if [ "${HARNESS_COMMON_LOADED:-0}" != "1" ]; then
  HARNESS_TLC_DIRS=()
  HARNESS_CLEANUP_PATHS=()
  HARNESS_TLA2TOOLS_JAR=""
  HARNESS_COMMON_LOADED=1
fi

# Not v1.8.0: upstream publishes that release again with other contents under the same tag.
HARNESS_TLA2TOOLS_VERSION="1.7.4"
HARNESS_TLA2TOOLS_URL="https://github.com/tlaplus/tlaplus/releases/download/v${HARNESS_TLA2TOOLS_VERSION}/tla2tools.jar"
HARNESS_TLA2TOOLS_SHA256="936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"

# Print the SHA-256 hex digest of a file, using whichever tool the host provides.
sha256_of() {
  if [ "$#" -lt 1 ] || [ ! -f "$1" ]; then
    return 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    return 1
  fi
}

# Require JDK 17+ (OpenJDK 21 is the tested runtime). Fails closed with exit 1
# when java is missing, cannot run, or its major version is empty/non-numeric.
# Never tries to install a JDK.
require_java() {
  local out rc major first
  if ! command -v java >/dev/null 2>&1; then
    printf 'FAIL: java not found; JDK 17+ (OpenJDK 21 tested) is required and is never auto-installed\n' >&2
    exit 1
  fi
  rc=0
  out="$(java -version 2>&1)" || rc=$?
  first="$(printf '%s\n' "$out" | sed -n '1p')"
  if [ "$rc" -ne 0 ]; then
    printf 'FAIL: java -version exited %s (%s); JDK 17+ is required and is never auto-installed\n' "$rc" "$first" >&2
    exit 1
  fi
  major="$(printf '%s\n' "$out" | awk -F'[".]' '/version/ {print $2; exit}')"
  case "${major:-}" in
    ''|*[!0-9]*)
      printf 'FAIL: cannot parse Java major version from "%s" (JDK 17+ required; never auto-installed)\n' "$first" >&2
      exit 1
      ;;
  esac
  if [ "$major" -lt 17 ]; then
    printf 'FAIL: Java major %s is too old; JDK 17+ (OpenJDK 21 tested) is required\n' "$major" >&2
    exit 1
  fi
  printf 'java %s\n' "$first"
}

# Resolve a SHA-256-pinned tla2tools.jar and print its path.
#
# Order: explicit TLA2TOOLS_JAR (must match the pinned digest), the requested
# destination path, shared caches, then a download to <dest>. The downloaded
# file is verified before an atomic `mv` into place. Returns non-zero on any
# missing tool or digest mismatch. The resolved path is also stored in the
# global HARNESS_TLA2TOOLS_JAR (available when not called in a subshell).
ensure_tla2tools() {
  local dest="${1:-${HARNESS_BUILD_DIR:-$PWD/build}/tla2tools.jar}"
  local override="${TLA2TOOLS_JAR:-}"
  local candidate got tmp
  if [ -n "$override" ]; then
    if [ ! -f "$override" ]; then
      printf 'FAIL: TLA2TOOLS_JAR=%s does not exist\n' "$override" >&2
      return 1
    fi
    got="$(sha256_of "$override" || true)"
    if [ "$got" != "$HARNESS_TLA2TOOLS_SHA256" ]; then
      printf 'FAIL: TLA2TOOLS_JAR=%s sha256 %s does not match pinned tla2tools v%s (%s)\n' \
        "$override" "${got:-missing}" "$HARNESS_TLA2TOOLS_VERSION" "$HARNESS_TLA2TOOLS_SHA256" >&2
      return 1
    fi
    HARNESS_TLA2TOOLS_JAR="$override"
    printf '%s\n' "$override"
    return 0
  fi
  for candidate in "$dest" "${HOME:-}/.cache/persona-formal/tla2tools.jar" "/tmp/tla-tools/tla2tools.jar"; do
    if [ -n "$candidate" ] && [ -f "$candidate" ]; then
      got="$(sha256_of "$candidate" || true)"
      if [ "$got" = "$HARNESS_TLA2TOOLS_SHA256" ]; then
        HARNESS_TLA2TOOLS_JAR="$candidate"
        printf '%s\n' "$candidate"
        return 0
      fi
    fi
  done
  if ! command -v curl >/dev/null 2>&1; then
    printf 'FAIL: pinned tla2tools v%s not found and curl is unavailable to fetch it\n' \
      "$HARNESS_TLA2TOOLS_VERSION" >&2
    return 1
  fi
  mkdir -p "$(dirname "$dest")" || return 1
  tmp="${dest}.tmp.$$"
  harness_register_cleanup_path "$tmp"
  printf 'fetching pinned tla2tools v%s ...\n' "$HARNESS_TLA2TOOLS_VERSION" >&2
  if ! curl -fsSL --retry 3 -o "$tmp" "$HARNESS_TLA2TOOLS_URL"; then
    rm -f "$tmp"
    printf 'FAIL: download of tla2tools v%s failed\n' "$HARNESS_TLA2TOOLS_VERSION" >&2
    return 1
  fi
  got="$(sha256_of "$tmp" || true)"
  if [ "$got" != "$HARNESS_TLA2TOOLS_SHA256" ]; then
    rm -f "$tmp"
    printf 'FAIL: downloaded tla2tools sha256 %s does not match pinned %s\n' \
      "${got:-missing}" "$HARNESS_TLA2TOOLS_SHA256" >&2
    return 1
  fi
  if ! mv -f "$tmp" "$dest"; then
    rm -f "$tmp"
    return 1
  fi
  HARNESS_TLA2TOOLS_JAR="$dest"
  printf '%s\n' "$dest"
  return 0
}

# Register a module directory whose TLC `states/` and `*_TTrace_*` artifacts
# must be cleaned on exit.
harness_register_tlc_dir() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    return 0
  fi
  HARNESS_TLC_DIRS+=("$1")
}

# Register an extra temporary path (for example a partial download) to remove
# on exit. Cleanup is idempotent, so removing a path that was already moved or
# deleted is harmless.
harness_register_cleanup_path() {
  if [ "$#" -lt 1 ] || [ -z "$1" ]; then
    return 0
  fi
  HARNESS_CLEANUP_PATHS+=("$1")
}

# Remove TLC `states/` and `*_TTrace_*` artifacts from each given directory.
# Safe to call repeatedly and when the artifacts do not exist.
cleanup_tlc_artifacts() {
  local d
  if [ "$#" -eq 0 ]; then
    return 0
  fi
  for d in "$@"; do
    if [ -z "$d" ]; then
      continue
    fi
    rm -rf "$d/states"
    rm -f "$d"/*_TTrace_*.tla "$d"/*_TTrace_*.bin
  done
  return 0
}

# Idempotent cleanup for all registered TLC directories and temporary paths.
harness_cleanup() {
  local d p
  for d in "${HARNESS_TLC_DIRS[@]+"${HARNESS_TLC_DIRS[@]}"}"; do
    cleanup_tlc_artifacts "$d" || true
  done
  for p in "${HARNESS_CLEANUP_PATHS[@]+"${HARNESS_CLEANUP_PATHS[@]}"}"; do
    if [ -n "$p" ]; then
      rm -rf "$p" || true
    fi
  done
  return 0
}

harness__on_exit() {
  local rc="$?"
  trap - EXIT
  trap - INT
  trap - TERM
  harness_cleanup || true
  exit "$rc"
}

# Install EXIT/INT/TERM traps that clean TLC artifacts while preserving the
# script's exact exit status (130 for INT, 143 for TERM).
harness_install_cleanup_trap() {
  trap harness__on_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}
