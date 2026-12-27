#!/bin/sh
# Builds padzones.app next to this script. Needs only Go.
set -eu
cd "$(dirname "$0")"
app=padzones.app
rm -rf "$app"
mkdir -p "$app/Contents/MacOS"
go build -ldflags='-s -w' -o "$app/Contents/MacOS/padzones" .
cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleName</key><string>padzones</string>
  <key>CFBundleIdentifier</key><string>local.padzones</string>
  <key>CFBundleExecutable</key><string>padzones</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>1.0</string>
  <key>LSMinimumSystemVersion</key><string>12.0</string>
  <key>LSUIElement</key><true/>
</dict></plist>
PLIST
codesign --force --sign - "$app"
echo "Built $app"
