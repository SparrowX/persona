#!/bin/bash
# Optional verified off-main stable pin attestations for a release train
# (issue #41294). Source this file and call release_supersedes_load with the
# candidate version before invoking `release check-next` or `release manifest`.
#
# Default is empty: no arguments are added and every ancestry gate behaves
# exactly as before. The list is read only from the verified release plan's
# "supersedes" array and the explicit PERSONA_RELEASE_SUPERSEDES setting
# (newline/comma/semicolon separated version=full-commit entries). Nothing is
# guessed or derived from Git history.

release_supersedes_load() {
  RELEASE_SUPERSEDES_ARGS=()
  RELEASE_SUPERSEDES_VERSION_ARGS=()
  local candidate_version="${1:-}"
  local candidate_channel="${2:-release}"
  local specs=""

  if [ -n "${PERSONA_RELEASE_PLAN:-}" ] && [ -f "$PERSONA_RELEASE_PLAN" ]; then
    specs="$(python3 - "$PERSONA_RELEASE_PLAN" <<'PY'
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as handle:
        data = json.load(handle)
except (OSError, ValueError):
    sys.exit(0)

value = data.get("supersedes")
if isinstance(value, list):
    for item in value:
        if isinstance(item, str) and "=" in item:
            print(item.strip())
PY
)"
  fi

  if [ -n "${PERSONA_RELEASE_SUPERSEDES:-}" ]; then
    while IFS= read -r item; do
      [ -n "$item" ] || continue
      if [ -n "$specs" ]; then
        specs="${specs}"$'\n'"$item"
      else
        specs="$item"
      fi
    done <<EOF
$(printf '%s' "$PERSONA_RELEASE_SUPERSEDES" | tr ',;' '\n\n')
EOF
  fi

  while IFS= read -r spec; do
    spec="$(printf '%s' "$spec" | tr -d '[:space:]')"
    [ -n "$spec" ] || continue
    if [[ ! "$spec" =~ ^[0-9A-Za-z._-]+=[0-9a-fA-F]{40}$ ]]; then
      echo "invalid supersedes entry (expected version=full-commit): $spec" >&2
      return 2
    fi
    RELEASE_SUPERSEDES_ARGS+=("--supersedes" "$spec")
  done <<EOF
$specs
EOF

  if [ "${#RELEASE_SUPERSEDES_ARGS[@]}" -gt 0 ]; then
    if [ -z "$candidate_version" ]; then
      echo "release_supersedes_load needs the candidate version" >&2
      return 2
    fi
    RELEASE_SUPERSEDES_VERSION_ARGS=("--version" "$candidate_version" "--channel" "$candidate_channel")
  fi
}
