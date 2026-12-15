# Run from the project root. Only use the operator's explicit hook directory.
set -eu
export RAGS_ROOT="$PWD"
export RAGS_SCOPE_FILE="$2"
LC_ALL=C
for script in "$1"/*; do
    [ -f "$script" ] || continue
    case "$script" in
        *.sh) interpreter=sh ;;
        *.py) interpreter=python3 ;;
        *) continue ;;
    esac
    echo "Running update hook: $script" >&2
    if [ -x "$script" ]; then
        "$script" >&2
    else
        "$interpreter" "$script" >&2
    fi
done
