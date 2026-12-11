#!/usr/bin/env bash
# Builds WebApps Shell's installers into dist/, or, with APP, an app's own installers, which install the shell with
# that app and open it:
#   <file>-<version>-macos-universal.pkg                    (pkgbuild + productbuild)
#   <file>-<version>-windows-{x64,arm64}-setup.exe          (Inno Setup, run under wine in Docker)
#   <file>-<version>-linux-{amd64,arm64}.run                (self-extracting shell script)
# <file> is webapps-shell, or the app's id. Runs on macOS with Go, python3, the Xcode command line tools (lipo,
# pkgbuild, productbuild, iconutil, sips) and Docker; windows and linux also run on Linux with Go, python3 and Docker,
# with the icons made on macOS (the icons target).
#
#   installers/build.sh                    all three
#   installers/build.sh macos linux        only those
#   installers/build.sh icons              icon-256.png and icon.ico into ICONS, from its icon.svg (macOS)
# Environment:
#   APP        an app's folder, as `webapps-shell install` takes it: the installers carry it in apps/ beside the
#              program, are named after it and open it, at its version and with its icon
#   VERSION    (0.1.0, or the app's), BUNDLE_ID (local.webapps-shell, or local.<the app's id>)
#   ICONS      a folder with icon.svg (macOS) or icon-256.png and icon.ico (without sips): installers/icon, or with
#              APP, the app's icon (macOS) and nothing else
#   INNO_IMAGE (the Inno Setup image, pinned), SRC (the Go source to build, default: this repository), DIST (dist/)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HERE="$ROOT/installers"
DIST="${DIST:-$ROOT/dist}"
SRC="${SRC:-$ROOT}"
INNO_IMAGE="${INNO_IMAGE:-amake/innosetup@sha256:26a5d82c288fb243aacb5919e528fe3a35a11ec510cbcd79131b32d2c28a2d19}"
APP="${APP:-}"
TARGETS=("$@")
[ ${#TARGETS[@]} -gt 0 ] || TARGETS=(macos windows linux)

# What the installers are of: the shell, or an app with it.
NAME="WebApps Shell" FILE=webapps-shell OPEN=open SVG="" CROP=1 ABOUT="an app that opens your local web apps in your browser"
if [ -n "$APP" ]; then
	APP="$(cd "$APP" && pwd)"
	manifest() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$APP/app.json" "$1"; }
	FILE="$(manifest id)"
	NAME="$(manifest name)"
	VERSION="${VERSION:-$(manifest version)}"
	OPEN="open -app $FILE"
	SVG="$APP/$(manifest icon)"
	CROP=0 # an app's icon is its own, edge to edge
	ABOUT="with WebApps Shell, which runs it and opens it in your browser"
fi
VERSION="${VERSION:-0.1.0}"
BUNDLE_ID="${BUNDLE_ID:-local.$FILE}"
ICONS="${ICONS:-$HERE/icon}"
[ -n "$SVG" ] || SVG="$ICONS/icon.svg"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/webapps-shell-installers.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$DIST"

say() { printf '\n== %s\n' "$*"; }

# fill TEMPLATE OUT KEY=VALUE...: the template with each @KEY@ replaced by its value, as it is.
fill() {
	python3 - "$@" <<'EOF'
import sys
src, out, *pairs = sys.argv[1:]
text = open(src, encoding="utf-8").read()
for pair in pairs:
    key, value = pair.split("=", 1)
    text = text.replace("@" + key + "@", value)
open(out, "w", encoding="utf-8").write(text)
EOF
}

# gobuild GOOS GOARCH OUT
gobuild() {
	(cd "$SRC" && CGO_ENABLED=0 GOOS="$1" GOARCH="$2" go build -trimpath -ldflags "-s -w" -o "$3" .)
}

# ship DIR: the app, in DIR/apps/<its id>, where the program installs it from when it opens.
ship() {
	[ -n "$APP" ] || return 0
	mkdir -p "$1/apps"
	cp -R "$APP" "$1/apps/$FILE"
}

# Icons, from the SVG (macOS's sips draws SVG); without sips, the Windows and Linux ones kept in ICONS.
png() { sips -z "$2" "$2" "$1" --out "$3" >/dev/null; }
if command -v sips >/dev/null; then
	say "Icons"
	sips -s format png "$SVG" --out "$WORK/icon-src.png" >/dev/null
	png "$WORK/icon-src.png" 1024 "$WORK/icon-1024.png"
	if [ "$CROP" = 1 ]; then
		# The shell's Windows and Linux icons go edge to edge: crop away the macOS-style margin.
		sips -c 824 824 "$WORK/icon-1024.png" --out "$WORK/icon-square.png" >/dev/null
	else
		cp "$WORK/icon-1024.png" "$WORK/icon-square.png"
	fi
fi

# make_ico OUT PNG...: an .ico of PNG images (Windows Vista and later read PNG entries).
make_ico() {
	local out="$1"
	shift
	le16() { printf "\\x$(printf %02x $(($1 & 255)))\\x$(printf %02x $(($1 >> 8 & 255)))"; }
	le32() { le16 $(($1 & 65535)); le16 $(($1 >> 16 & 65535)); }
	local offset=$((6 + 16 * $#)) f size w
	{
		le16 0; le16 1; le16 $#
		for f in "$@"; do
			size=$(wc -c <"$f" | tr -d ' ')
			w=$(sips -g pixelWidth "$f" | awk '/pixelWidth/ { print $2 }')
			[ "$w" -ge 256 ] && w=0
			printf "\\x$(printf %02x "$w")\\x$(printf %02x "$w")\\x00\\x00"
			le16 1; le16 32; le32 "$size"; le32 "$offset"
			offset=$((offset + size))
		done
		cat "$@"
	} >"$out"
}

build_macos() {
	say "macOS: universal binary"
	gobuild darwin arm64 "$WORK/darwin-arm64"
	gobuild darwin amd64 "$WORK/darwin-amd64"
	local min
	min="$(for f in "$WORK"/darwin-*; do otool -l "$f" | awk '/minos/ { print $2; exit }'; done | sort -V | tail -1)"

	say "macOS: $NAME.app (macOS $min or later)"
	local root="$WORK/mac-root" app="$WORK/mac-root/$NAME.app"
	mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$app/Contents/Resources" "$WORK/mac-res"
	lipo -create -output "$app/Contents/Helpers/webapps-shell" "$WORK/darwin-arm64" "$WORK/darwin-amd64"
	ship "$app/Contents/Helpers"
	fill "$HERE/macos/launcher.sh" "$app/Contents/MacOS/$NAME" "OPEN=$OPEN"
	chmod 755 "$app/Contents/MacOS/$NAME"
	local subs=("NAME=$NAME" "BUNDLE_ID=$BUNDLE_ID" "VERSION=$VERSION" "MIN_MACOS=$min" "FILE=$FILE" "ABOUT=$ABOUT")
	fill "$HERE/macos/Info.plist" "$app/Contents/Info.plist" "${subs[@]}"
	plutil -lint "$app/Contents/Info.plist" >/dev/null
	local set="$WORK/AppIcon.iconset" s page
	mkdir -p "$set"
	for s in 16 32 128 256 512; do
		png "$WORK/icon-1024.png" "$s" "$set/icon_${s}x${s}.png"
		png "$WORK/icon-1024.png" $((s * 2)) "$set/icon_${s}x${s}@2x.png"
	done
	iconutil -c icns -o "$app/Contents/Resources/AppIcon.icns" "$set"
	xattr -cr "$root"

	say "macOS: package"
	pkgbuild --analyze --root "$root" "$WORK/component.plist" >/dev/null
	plutil -replace 0.BundleIsRelocatable -bool false "$WORK/component.plist"
	mkdir -p "$WORK/mac-pkgs"
	pkgbuild --root "$root" --component-plist "$WORK/component.plist" --identifier "$BUNDLE_ID" \
		--version "$VERSION" --install-location /Applications "$WORK/mac-pkgs/$FILE.pkg" >/dev/null
	fill "$HERE/macos/distribution.xml" "$WORK/distribution.xml" "${subs[@]}"
	for page in welcome conclusion; do fill "$HERE/macos/resources/$page.html" "$WORK/mac-res/$page.html" "${subs[@]}"; done
	productbuild --distribution "$WORK/distribution.xml" --resources "$WORK/mac-res" \
		--package-path "$WORK/mac-pkgs" "$DIST/$FILE-$VERSION-macos-universal.pkg" >/dev/null
	echo "$DIST/$FILE-$VERSION-macos-universal.pkg"
}

build_windows() {
	local stage="$WORK/win" arch goarch
	mkdir -p "$stage/out"
	chmod a+rwx "$stage/out" # the image runs Inno Setup as a user of its own, which writes the setups here
	if [ -f "$WORK/icon-square.png" ]; then
		for s in 16 24 32 48 64 256; do png "$WORK/icon-square.png" "$s" "$WORK/ico-$s.png"; done
		make_ico "$stage/icon.ico" "$WORK"/ico-{16,24,32,48,64,256}.png
	else
		cp "$ICONS/icon.ico" "$stage/"
	fi
	cp "$HERE/windows/webapps-shell.iss" "$stage/"
	for arch in x64 arm64; do
		goarch=$([ "$arch" = x64 ] && echo amd64 || echo arm64)
		say "Windows $arch: webapps-shell.exe and the setup of $NAME"
		mkdir -p "$stage/$arch"
		gobuild windows "$goarch" "$stage/$arch/webapps-shell.exe"
		cp "$stage/icon.ico" "$stage/$arch/"
		ship "$stage/$arch"
		docker run --rm --platform linux/amd64 -v "$stage:/work" -w /work "$INNO_IMAGE" \
			/Qp "/DArch=$arch" "/DVersion=$VERSION" "/DStage=$arch" "/DTitle=$NAME" "/DStem=$FILE" \
			"/DOpenArgs=$OPEN" webapps-shell.iss
	done
	cp "$stage"/out/*.exe "$DIST/"
	ls "$stage/out" | sed "s|^|$DIST/|"
}

build_linux() {
	local arch ROOT_OWNED=(--uid 0 --gid 0) # the payload's files as root's: bsdtar's words, and GNU tar's
	if tar --version 2>/dev/null | grep -q GNU; then ROOT_OWNED=(--owner=0 --group=0 --numeric-owner); fi
	if [ -f "$WORK/icon-square.png" ]; then png "$WORK/icon-square.png" 256 "$WORK/icon-256.png"; else cp "$ICONS/icon-256.png" "$WORK/"; fi
	for arch in amd64 arm64; do
		say "Linux $arch: the self-extracting installer of $NAME"
		local payload="$WORK/linux-$arch" run="$DIST/$FILE-$VERSION-linux-$arch.run"
		mkdir -p "$payload"
		gobuild linux "$arch" "$payload/webapps-shell"
		cp "$WORK/icon-256.png" "$payload/icon.png"
		ship "$payload"
		fill "$HERE/linux/installer.sh" "$run" "VERSION=$VERSION" "ARCH=$arch" "NAME=$NAME" "FILE=$FILE" "OPEN=$OPEN"
		(cd "$payload" && COPYFILE_DISABLE=1 tar -czf - --no-xattrs "${ROOT_OWNED[@]}" ./*) >>"$run"
		chmod 755 "$run"
		echo "$run"
	done
}

# The Windows and Linux icons, kept in ICONS for a build without sips.
build_icons() {
	mkdir -p "$ICONS"
	for s in 16 24 32 48 64 256; do png "$WORK/icon-square.png" "$s" "$WORK/ico-$s.png"; done
	make_ico "$ICONS/icon.ico" "$WORK"/ico-{16,24,32,48,64,256}.png
	png "$WORK/icon-square.png" 256 "$ICONS/icon-256.png"
	echo "$ICONS/icon.ico $ICONS/icon-256.png"
}

for t in "${TARGETS[@]}"; do
	case "$t" in
	macos | windows | linux | icons) "build_$t" ;;
	*) echo "Unknown target: $t (macos, windows, linux, icons)" >&2; exit 2 ;;
	esac
done
say "Built"
ls -l "$DIST"
