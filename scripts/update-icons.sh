#!/usr/bin/env sh
# Regenerates internal/kitchenowl/icons.txt from the KitchenOwl frontend's icon
# map (kitchenowl/lib/item_icons.dart). Item icons are plain strings in the API;
# only names from this map render in the apps.
set -eu
ref="${1:-main}"
url="https://raw.githubusercontent.com/TomBursch/kitchenowl/${ref}/kitchenowl/lib/item_icons.dart"
out="$(dirname "$0")/../internal/kitchenowl/icons.txt"
curl -fsSL "$url" \
  | sed -n '/map = {/,/};/p' \
  | sed -n 's/^ *"\([a-z0-9_]*\)":.*/\1/p' \
  | sort -u > "$out"
echo "wrote $(wc -l < "$out") icons to $out"
