#!/usr/bin/env python3
"""Merge setup-manifest.json (the reader setup card, not in the release
manifest) into a manifest and print the result.
Usage: setup-manifest.py <manifest.json> <setup-manifest.json>
Used by scripts/dev-bundle.sh; pinned by src/settingstypes_test.go."""
import json
import sys

m = json.load(open(sys.argv[1]))
s = json.load(open(sys.argv[2]))
m["min_pos_version"] = s["min_pos_version"]
m["permissions"] += [p for p in s["permissions"] if p not in m["permissions"]]
m["entries"] += s["entries"]
m["hooks"] += s["hooks"]
for setting in m["settings"]:
    if setting["key"] in s["setting_defaults"]:
        setting["default_value"] = s["setting_defaults"][setting["key"]]
json.dump(m, sys.stdout, indent=2, ensure_ascii=False)
print()
