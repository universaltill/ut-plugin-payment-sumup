#!/usr/bin/env bash
# LOCAL DEBUG ONLY. Builds an importable bundle with the reader setup card and
# the capabilities preview on:
#   dist/bin/<plugin-id>_<version>-dev<N>_universal.tar.gz
# The repo's manifest.json is not touched. min_pos_version becomes 0.36.3
# because a debug till reports version "dev", which reads as 0. The bundle is
# unsigned: import it with the debug-only skip_signature field (devplugins
# build of the till). Never publish it.
# Usage: scripts/dev-bundle.sh [N]   (default N=1)
set -euo pipefail
cd "$(dirname "$0")/.."
N="${1:-1}"
scripts/build.sh
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
python3 scripts/setup-manifest.py manifest.json setup-manifest.json > "$STAGE/merged.json"
NAME=$(python3 - "$N" "$STAGE" <<'PY'
import json, os, sys
n, stage = sys.argv[1:]
m = json.load(open(os.path.join(stage, "merged.json")))
m["version"] += "-dev" + n
m["min_pos_version"] = "0.36.3"
json.dump(m, open(os.path.join(stage, "manifest.json"), "w"), indent=2, ensure_ascii=False)
print(f"{m['id']}_{m['version']}")
PY
)
cp -R bin locales README.md "$STAGE/"
OUT="dist/bin/${NAME}_universal.tar.gz"
mkdir -p dist/bin
COPYFILE_DISABLE=1 tar -czf "$OUT" -C "$STAGE" manifest.json README.md bin locales
echo "dev bundle $OUT (unsigned)"
