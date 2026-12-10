#!/usr/bin/env bash
# Generates the PNG app icons in web/icons/ from web/icon.svg (#291).
#
# Outputs (all committed; rerun this script after editing icon.svg):
#   icon-192.png, icon-512.png   the SVG rasterised as is (rounded tile)
#   icon-maskable-512.png        full-bleed background, artwork scaled to 80%
#                                so it stays inside the maskable safe zone
#   apple-touch-icon.png         180x180, same full-bleed art (iOS rounds it)
#
# Requires inkscape (rasteriser). Output is deterministic for a given
# inkscape version: no timestamps are embedded.
#
# Run from anywhere:  scripts/gen-icons.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
src="$root/web/icon.svg"
out="$root/web/icons"
command -v inkscape >/dev/null || { echo "gen-icons: inkscape is required but not found in PATH" >&2; exit 1; }
command -v python3 >/dev/null || { echo "gen-icons: python3 is required but not found in PATH" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$out"

# The maskable SVG paints a full-bleed square in the manifest background_color
# (web/manifest.json) and embeds the WHOLE of icon.svg, content of the root
# <svg> element unchanged, inside a <g> scaled to 80% (maskable safe zone).
# icon.svg's own rounded tile has that same color, so its corners vanish into
# the square. Requirements on icon.svg: root <svg> with viewBox="0 0 128 128";
# otherwise this fails instead of producing a wrong icon.
python3 -I - "$src" "$root/web/manifest.json" "$tmp/maskable.svg" <<'PY'
import json, re, sys
src, manifest, dst = sys.argv[1:4]
svg = open(src, encoding="utf-8").read()
m = re.search(r"<svg\b([^>]*)>(.*)</svg>\s*$", svg, re.S)
if not m or not re.search(r'viewBox="0 0 128 128"', m.group(1)):
    sys.exit('gen-icons: %s must be a single root <svg> with viewBox="0 0 128 128"' % src)
color = json.load(open(manifest, encoding="utf-8")).get("background_color", "")
if not re.fullmatch(r"#[0-9a-fA-F]{3,8}", color):
    sys.exit("gen-icons: %s needs a hex background_color, got %r" % (manifest, color))
open(dst, "w", encoding="utf-8").write(
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128">\n'
    '  <rect width="128" height="128" fill="%s"/>\n'
    '  <g transform="translate(12.8 12.8) scale(0.8)">%s</g>\n</svg>\n' % (color, m.group(2)))
PY

render() { # svg size outfile
  inkscape "$1" --export-type=png --export-width="$2" --export-height="$2" \
    --export-filename="$3" >/dev/null || { echo "gen-icons: inkscape failed rendering $1 to $3" >&2; exit 1; }
}

render "$src" 192 "$out/icon-192.png"
render "$src" 512 "$out/icon-512.png"
render "$tmp/maskable.svg" 512 "$out/icon-maskable-512.png"
render "$tmp/maskable.svg" 180 "$out/apple-touch-icon.png"
echo "gen-icons: wrote $(ls "$out" | wc -l) files to web/icons"
