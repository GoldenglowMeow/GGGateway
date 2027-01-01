#!/bin/sh
# Regenerate the data-only Windows resources after changing the shared icon.
set -eu
cd "$(dirname "$0")"
source_dir=$PWD
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
# The source is the same full-bleed icon used in the mobile asset catalogs.
# Keep transparent corners and native sizes for Explorer, title bar and tray.
convert "$source_dir/../../../shared/assets/AppIcon.png" \
  \( -size 1024x1024 xc:none -fill white -draw 'roundrectangle 0,0 1023,1023 218,218' \) \
  -compose CopyOpacity -composite -strip -define icon:auto-resize=256,128,64,48,40,32,24,20,16 gateway.ico
cp "$source_dir/app.manifest" .
printf '1 ICON "gateway.ico"\n1 24 "app.manifest"\n' > gateway.rc
llvm-rc /no-preprocess /FO gateway.res gateway.rc
llvm-cvtres /MACHINE:X64 /TIMESTAMP:0 /OUT:gateway.syso gateway.res
cp gateway.syso "$source_dir/../../cmd/gggateway/resources_windows_amd64.syso"
