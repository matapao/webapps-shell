#!/usr/bin/env bash
# Builds WebApps Shell's installers into dist/:
#   webapps-shell-<version>-macos-universal.pkg                    (pkgbuild + productbuild)
#   webapps-shell-<version>-windows-{x64,arm64}-setup.exe          (Inno Setup, run under wine in Docker)
#   webapps-shell-<version>-linux-{amd64,arm64}.run                (self-extracting shell script)
# Runs on macOS with Go, the Xcode command line tools (lipo, pkgbuild, productbuild, iconutil, sips) and Docker;
# windows and linux also run on Linux with Go and Docker, with the icons made on macOS (installers/build.sh icons).
#
#   installers/build.sh                    all three
#   installers/build.sh macos linux        only those
# Environment: VERSION (0.1.0), BUNDLE_ID (local.webapps-shell), INNO_IMAGE (the Inno Setup image, pinned),
# SRC (the Go source to build, default: this repository).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HERE="$ROOT/installers"
DIST="$ROOT/dist"
VERSION="${VERSION:-0.1.0}"
BUNDLE_ID="${BUNDLE_ID:-local.webapps-shell}"
SRC="${SRC:-$ROOT}"
INNO_IMAGE="${INNO_IMAGE:-amake/innosetup@sha256:26a5d82c288fb243aacb5919e528fe3a35a11ec510cbcd79131b32d2c28a2d19}"
TARGETS=("$@")
[ ${#TARGETS[@]} -gt 0 ] || TARGETS=(macos windows linux)

WORK="$(mktemp -d "${TMPDIR:-/tmp}/webapps-shell-installers.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$DIST"

say() { printf '\n== %s\n' "$*"; }

# gobuild GOOS GOARCH OUT
gobuild() {
	(cd "$SRC" && CGO_ENABLED=0 GOOS="$1" GOARCH="$2" go build -trimpath -ldflags "-s -w" -o "$3" .)
}

# Icons, from icon/icon.svg (macOS's sips draws SVG); without sips, the Windows and Linux ones kept in icon/.
png() { sips -z "$2" "$2" "$1" --out "$3" >/dev/null; }
if command -v sips >/dev/null; then
	say "Icons"
	sips -s format png "$HERE/icon/icon.svg" --out "$WORK/icon-1024.png" >/dev/null
	# Windows and Linux icons go edge to edge: crop away the macOS-style margin.
	sips -c 824 824 "$WORK/icon-1024.png" --out "$WORK/icon-square.png" >/dev/null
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

	say "macOS: WebApps Shell.app (macOS $min or later)"
	local root="$WORK/mac-root" app="$WORK/mac-root/WebApps Shell.app"
	mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$app/Contents/Resources"
	lipo -create -output "$app/Contents/Helpers/webapps-shell" "$WORK/darwin-arm64" "$WORK/darwin-amd64"
	install -m 755 "$HERE/macos/launcher.sh" "$app/Contents/MacOS/WebApps Shell"
	sed -e "s/@BUNDLE_ID@/$BUNDLE_ID/g" -e "s/@VERSION@/$VERSION/g" -e "s/@MIN_MACOS@/$min/g" \
		"$HERE/macos/Info.plist" >"$app/Contents/Info.plist"
	plutil -lint "$app/Contents/Info.plist" >/dev/null
	local set="$WORK/AppIcon.iconset" s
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
		--version "$VERSION" --install-location /Applications "$WORK/mac-pkgs/webapps-shell.pkg" >/dev/null
	sed -e "s/@BUNDLE_ID@/$BUNDLE_ID/g" -e "s/@VERSION@/$VERSION/g" -e "s/@MIN_MACOS@/$min/g" \
		"$HERE/macos/distribution.xml" >"$WORK/distribution.xml"
	productbuild --distribution "$WORK/distribution.xml" --resources "$HERE/macos/resources" \
		--package-path "$WORK/mac-pkgs" "$DIST/webapps-shell-$VERSION-macos-universal.pkg" >/dev/null
	echo "dist/webapps-shell-$VERSION-macos-universal.pkg"
}

build_windows() {
	local stage="$WORK/win" arch goarch
	mkdir -p "$stage/out"
	chmod a+rwx "$stage/out" # the image runs Inno Setup as a user of its own, which writes the setups here
	if [ -f "$WORK/icon-square.png" ]; then
		for s in 16 24 32 48 64 256; do png "$WORK/icon-square.png" "$s" "$WORK/ico-$s.png"; done
		make_ico "$stage/webapps-shell.ico" "$WORK"/ico-{16,24,32,48,64,256}.png
	else
		cp "$HERE/icon/webapps-shell.ico" "$stage/"
	fi
	cp "$HERE/windows/webapps-shell.iss" "$stage/"
	for arch in x64 arm64; do
		goarch=$([ "$arch" = x64 ] && echo amd64 || echo arm64)
		say "Windows $arch: webapps-shell.exe and its setup"
		mkdir -p "$stage/$arch"
		gobuild windows "$goarch" "$stage/$arch/webapps-shell.exe"
		cp "$stage/webapps-shell.ico" "$stage/$arch/"
		docker run --rm --platform linux/amd64 -v "$stage:/work" -w /work "$INNO_IMAGE" \
			/Qp "/DArch=$arch" "/DVersion=$VERSION" "/DStage=$arch" webapps-shell.iss
	done
	cp "$stage"/out/*.exe "$DIST/"
	ls "$stage/out" | sed 's|^|dist/|'
}

build_linux() {
	local arch ROOT_OWNED=(--uid 0 --gid 0) # the payload's files as root's: bsdtar's words, and GNU tar's
	if tar --version 2>/dev/null | grep -q GNU; then ROOT_OWNED=(--owner=0 --group=0 --numeric-owner); fi
	if [ -f "$WORK/icon-square.png" ]; then png "$WORK/icon-square.png" 256 "$WORK/icon-256.png"; else cp "$HERE/icon/icon-256.png" "$WORK/"; fi
	for arch in amd64 arm64; do
		say "Linux $arch: self-extracting installer"
		local payload="$WORK/linux-$arch" run="$DIST/webapps-shell-$VERSION-linux-$arch.run"
		mkdir -p "$payload"
		gobuild linux "$arch" "$payload/webapps-shell"
		cp "$WORK/icon-256.png" "$payload/icon.png"
		sed -e "s/@VERSION@/$VERSION/g" -e "s/@ARCH@/$arch/g" "$HERE/linux/installer.sh" >"$run"
		COPYFILE_DISABLE=1 tar -czf - --no-xattrs "${ROOT_OWNED[@]}" -C "$payload" webapps-shell icon.png >>"$run"
		chmod 755 "$run"
		echo "dist/$(basename "$run")"
	done
}

# The Windows and Linux icons, kept in icon/ for a build without sips.
build_icons() {
	for s in 16 24 32 48 64 256; do png "$WORK/icon-square.png" "$s" "$WORK/ico-$s.png"; done
	make_ico "$HERE/icon/webapps-shell.ico" "$WORK"/ico-{16,24,32,48,64,256}.png
	png "$WORK/icon-square.png" 256 "$HERE/icon/icon-256.png"
	echo "installers/icon/webapps-shell.ico installers/icon/icon-256.png"
}

for t in "${TARGETS[@]}"; do
	case "$t" in
	macos | windows | linux | icons) "build_$t" ;;
	*) echo "Unknown target: $t (macos, windows, linux, icons)" >&2; exit 2 ;;
	esac
done
say "Built"
ls -l "$DIST"
