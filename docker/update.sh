#!/usr/bin/env bash
set -euo pipefail

hooks=${RAGS_UPDATE_HOOKS_DIR:-}
args=()
explicit_scope=false
while (( $# )); do
    case "$1" in
        --hooks-dir) hooks=${2:?missing hook directory}; shift ;;
        --hooks-dir=*) hooks=${1#*=} ;;
        --scope|--scope=*) explicit_scope=true; args+=("$1") ;;
        --help|-h) hooks=""; args=("--help"); break ;;
        *) args+=("$1") ;;
    esac
    shift
done
if [[ -n "$hooks" ]]; then
    hooks=$(cd "$hooks" && pwd -P)
fi

cd "$(dirname "$0")"
container=$(docker compose ps --status running -q rags)
if [[ -z "$container" ]]; then
    echo "error: rags container is not running; start with: docker compose up -d" >&2
    exit 1
fi

if [[ -n "$hooks" ]]; then
    # The host can reach source repositories outside the document bind mount.
    root=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/docs"}}{{.Source}}{{end}}{{end}}' "$container")
    [[ -n "$root" && -d "$root/.rags" ]] || { echo "missing document mount" >&2; exit 1; }
    runner="$PWD/../internal/project/update-hooks.sh"
    # Serialize host workflows. During sync take the same lock as native updates.
    exec 8<"$root"
    exec 9<"$root/.rags"
    flock -n 8 && flock -n 9 || { echo "an update is already running" >&2; exit 1; }
    scopes=$(mktemp)
    trap 'rm -f -- "$scopes"' EXIT
    (cd "$root" && sh "$runner" "$hooks" "$scopes")
    if [[ "$explicit_scope" == false ]]; then
        while IFS= read -r scope || [[ -n "$scope" ]]; do
            if [[ -n "$scope" ]]; then
                args+=(--scope "$scope")
            fi
        done < "$scopes"
    fi
    # The in-container CLI acquires this lock again before reading state.
    exec 9<&-
fi

docker compose exec -T -e RAGS_UPDATE_HOOKS_DIR= -w /data/docs rags rags update "${args[@]}"
