#!/usr/bin/env bash
# Builds the installers of WebApps, the shell, into dist/, or, with APP, an app's own installers. Each installs
# WebApps, or updates the WebApps already there, the one app the person opens; an app's own installer carries the
# app too, which WebApps adds to the apps it has as it starts, and opens it once installed where it can (Windows):
#   <file>-<version>-macos-universal.pkg                    (pkgbuild + productbuild)
#   <file>-<version>-windows-{x64,arm64}-setup.exe          (Inno Setup, run under wine in Docker)
#   <file>-<version>-linux-{amd64,arm64}.run                (self-extracting shell script)
# <file> and <version> are webapps-shell and VERSION, or the app's id and version. Runs on macOS with Go, python3, the Xcode command line tools (lipo,
# pkgbuild, productbuild, iconutil, sips, codesign; osacompile is macOS's own) and Docker; windows and linux also run on Linux with Go, python3 and Docker,
# with the icons made on macOS (the icons target).
#
#   installers/build.sh                    all three
#   installers/build.sh macos linux        only those
#   installers/build.sh icons              icon-256.png and icon.ico into ICONS, from its icon.svg (macOS)
# Environment:
#   APP        an app's folder, as `webapps-shell install` takes it: the installers carry it in apps/ beside the
#              program and are named after it, at its version
#   VERSION    WebApps' own (0.1.0); BUNDLE_ID (sh.webapps.shell)
#   ICONS      a folder with icon.svg (macOS) or icon-256.png and icon.ico (without sips): installers/icon
#   INNO_IMAGE (the Inno Setup image, pinned), SRC (the Go source to build, default: this repository), DIST (dist/)
# A macOS package that opens where it is downloaded, as any other, is signed and notarized by Apple: give
#   MAC_SIGN            a "Developer ID Application: …" identity in the keychain (its name or SHA-1): the app, with
#                       the hardened runtime and a secure timestamp
#   MAC_INSTALLER_SIGN  a "Developer ID Installer: …" identity: the package
#   MAC_NOTARY          a notarytool profile in the keychain (xcrun notarytool store-credentials NAME …): the package
#                       is notarized, the ticket stapled to it, and Gatekeeper asked whether it would open it
# Without them it is signed ad hoc: it installs on the computer that built it, and a downloaded one is refused.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HERE="$ROOT/installers"
DIST="${DIST:-$ROOT/dist}"
SRC="${SRC:-$ROOT}"
INNO_IMAGE="${INNO_IMAGE:-amake/innosetup@sha256:26a5d82c288fb243aacb5919e528fe3a35a11ec510cbcd79131b32d2c28a2d19}"
APP="${APP:-}"
TARGETS=("$@")
[ ${#TARGETS[@]} -gt 0 ] || TARGETS=(macos windows linux)

# What is installed is WebApps, whichever installer it is: its name, its bundle, its folder and its menu entries are
# the same, so an installer updates the WebApps already there. Its icon opens WebApps (OPEN); an app's installer
# opens the app in it once installed (FIRST). CARRIES says in the installers' words what it carries.
NAME=WebApps OPEN=open VERSION="${VERSION:-0.1.0}"
FILE=webapps-shell FILE_VERSION="$VERSION" FIRST=open CARRIES="" APP_NAME=WebApps
BUNDLE_ID="${BUNDLE_ID:-sh.webapps.shell}"
ICONS="${ICONS:-$HERE/icon}"
SVG="$ICONS/icon.svg"
[[ "$VERSION" =~ ^[A-Za-z0-9][A-Za-z0-9._+-]{0,62}$ && "$VERSION" != *. ]] || { echo "Invalid version" >&2; exit 2; }
[[ "$BUNDLE_ID" =~ ^[A-Za-z0-9][A-Za-z0-9.-]+$ ]] || { echo "Invalid bundle id" >&2; exit 2; }
MAC_SIGN="${MAC_SIGN:-}" MAC_INSTALLER_SIGN="${MAC_INSTALLER_SIGN:-}" MAC_NOTARY="${MAC_NOTARY:-}"
# Apple notarizes only what a Developer ID signed, the app and the package both.
if [[ -n "$MAC_INSTALLER_SIGN" && -z "$MAC_SIGN" || -n "$MAC_NOTARY" && -z "$MAC_INSTALLER_SIGN" ]]; then
	echo "MAC_INSTALLER_SIGN needs MAC_SIGN, and MAC_NOTARY needs both" >&2
	exit 2
fi
WORK="$(mktemp -d "${TMPDIR:-/tmp}/webapps-shell-installers.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
if [ -n "$APP" ]; then
	# Only the checked id and version enter filenames or executable templates. The display name stays in app.json.
	python3 "$HERE/stage.py" "$APP" "$WORK" >"$WORK/metadata"
	{ read -r FILE; read -r FILE_VERSION; } <"$WORK/metadata"
	FIRST="open -app $FILE"
	CARRIES="$FILE"
	APP_NAME="$FILE"
fi
# The program carries the licenses of what it is built from (internal/shell/page/notices.txt): never an old list.
if [ "$SRC" = "$ROOT" ]; then python3 -I "$HERE/notices.py" --check; fi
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
	cp -R "$WORK/apps" "$WORK/carried-files" "$1/"
}

# Icons, from the SVG (macOS's sips draws SVG); without sips, the Windows and Linux ones kept in ICONS.
png() { sips -z "$2" "$2" "$1" --out "$3" >/dev/null; }
if command -v sips >/dev/null; then
	say "Icons"
	sips -s format png "$SVG" --out "$WORK/icon-src.png" >/dev/null
	png "$WORK/icon-src.png" 1024 "$WORK/icon-1024.png"
	# The Windows and Linux icons go edge to edge: crop away the macOS-style margin.
	sips -c 824 824 "$WORK/icon-1024.png" --out "$WORK/icon-square.png" >/dev/null
fi

# Windows Vista and later read PNG images in the icon directory.
make_ico() {
	local s sizes=(16 24 32 48 64 256)
	for s in "${sizes[@]}"; do png "$WORK/icon-square.png" "$s" "$WORK/ico-$s.png"; done
	python3 - "$1" "$WORK" "${sizes[@]}" <<'EOF'
from pathlib import Path
from struct import pack
import sys

target, folder = map(Path, sys.argv[1:3])
sizes = list(map(int, sys.argv[3:]))
images = [(folder / f"ico-{s}.png").read_bytes() for s in sizes]
offset = 6 + 16 * len(images)
with target.open("wb") as out:
    out.write(pack("<HHH", 0, 1, len(images)))
    for size, image in zip(sizes, images):
        width = size % 256  # 0 means 256
        out.write(pack("<BBBBHHII", width, width, 0, 0, 1, 32, len(image), offset))
        offset += len(image)
    out.writelines(images)
EOF
}

build_macos() {
	# The identities and the notary's profile are checked before anything is built, so a release fails at once.
	local sign=(--force --sign -) pkgsign=() id
	if [ -n "$MAC_SIGN" ]; then
		for id in "$MAC_SIGN" "$MAC_INSTALLER_SIGN"; do
			[ -z "$id" ] || security find-identity -v | grep -F -- "$id" >/dev/null ||
				{ echo "No valid signing identity in the keychain: $id" >&2; exit 2; }
		done
		sign=(--force --options runtime --timestamp --sign "$MAC_SIGN")
	fi
	[ -z "$MAC_INSTALLER_SIGN" ] || pkgsign=(--sign "$MAC_INSTALLER_SIGN" --timestamp)
	if [ -n "$MAC_NOTARY" ]; then
		xcrun notarytool history --keychain-profile "$MAC_NOTARY" >/dev/null ||
			{ echo "The notary profile $MAC_NOTARY doesn't sign in (xcrun notarytool store-credentials)" >&2; exit 2; }
	fi

	say "macOS: universal binary"
	gobuild darwin arm64 "$WORK/darwin-arm64"
	gobuild darwin amd64 "$WORK/darwin-amd64"
	local min
	min="$(for f in "$WORK"/darwin-*; do otool -l "$f" | awk '/minos/ { print $2; exit }'; done | sort -V | tail -1)"

	say "macOS: $NAME.app (macOS $min or later)"
	local root="$WORK/mac-root" app="$WORK/mac-root/$NAME.app"
	mkdir -p "$root" "$WORK/mac-res"
	# Its executable is an AppleScript droplet, the one kind of launcher that, without a program of its own, is given
	# the .webapp files and webapps: links opened with it; it gives each to the program.
	fill "$HERE/macos/launcher.applescript" "$WORK/launcher.applescript" "OPEN=$OPEN"
	osacompile -o "$app" "$WORK/launcher.applescript"
	rm -rf "$app/Contents/_CodeSignature" "$app/Contents/Resources/droplet.icns" "$app/Contents/Resources/Assets.car"
	mkdir -p "$app/Contents/Helpers"
	lipo -create -output "$app/Contents/Helpers/webapps-shell" "$WORK/darwin-arm64" "$WORK/darwin-amd64"
	# What it carries is in its Resources, where a signed bundle keeps files that aren't code.
	ship "$app/Contents/Resources"
	local with="" added=""
	if [ -n "$CARRIES" ]; then
		with=", with <b>$CARRIES</b> in it"
		added="<p>$CARRIES is in it: open $NAME, then $CARRIES. If $NAME was already installed, it is updated and $CARRIES added to the apps it has.</p>"
	fi
	local subs=("NAME=$NAME" "BUNDLE_ID=$BUNDLE_ID" "VERSION=$VERSION" "MIN_MACOS=$min" "FILE=$FILE" "WITH=$with" "ADDED=$added")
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
	# Signed anew for itself, as its Info.plist and files are now: the program first, then the app (never --deep).
	codesign "${sign[@]}" "$app/Contents/Helpers/webapps-shell"
	codesign "${sign[@]}" "$app"
	codesign --verify --strict --deep "$app"

	say "macOS: package"
	pkgbuild --analyze --root "$root" "$WORK/component.plist" >/dev/null
	# An update goes where WebApps is, by its bundle id, whatever the person named it (its folder's name).
	plutil -replace 0.BundleIsRelocatable -bool true "$WORK/component.plist"
	# Whichever installer it is, it puts its WebApps in place, with what it carries, even over a newer one.
	plutil -replace 0.BundleIsVersionChecked -bool false "$WORK/component.plist"
	mkdir -p "$WORK/mac-pkgs"
	pkgbuild --root "$root" --component-plist "$WORK/component.plist" --identifier "$BUNDLE_ID" \
		--version "$VERSION" --install-location /Applications "$WORK/mac-pkgs/$FILE.pkg" >/dev/null
	fill "$HERE/macos/distribution.xml" "$WORK/distribution.xml" "${subs[@]}"
	for page in welcome conclusion; do fill "$HERE/macos/resources/$page.html" "$WORK/mac-res/$page.html" "${subs[@]}"; done
	# Made in WORK and moved to DIST once done: a package that failed notarization is never left among the others.
	local pkg="$WORK/$FILE-$FILE_VERSION-macos-universal.pkg"
	productbuild --distribution "$WORK/distribution.xml" --resources "$WORK/mac-res" \
		--package-path "$WORK/mac-pkgs" ${pkgsign[@]+"${pkgsign[@]}"} "$pkg" >/dev/null
	if [ -n "$MAC_NOTARY" ]; then
		say "macOS: notarized by Apple (this takes a few minutes)"
		xcrun notarytool submit "$pkg" --keychain-profile "$MAC_NOTARY" --wait --output-format json \
			>"$WORK/notary.json" || true
		local result status submission
		result="$(python3 -c '
import json, sys
r = json.load(open(sys.argv[1]))
print(r.get("status", "").replace(" ", "_"), r.get("id", ""))' "$WORK/notary.json" 2>/dev/null || true)"
		status="${result%% *}" submission="${result#* }"
		if [ "$status" != Accepted ]; then
			echo "Notarization: ${status:-no answer}" >&2
			[ -z "$submission" ] || xcrun notarytool log "$submission" --keychain-profile "$MAC_NOTARY" >&2 || true
			exit 1
		fi
		xcrun stapler staple "$pkg" >/dev/null
		xcrun stapler validate "$pkg" >/dev/null
		# What a person's Mac asks of a downloaded package before it opens it.
		spctl --assess --type install --verbose=2 "$pkg"
	elif [ -n "$MAC_SIGN" ]; then
		echo "Signed, not notarized (MAC_NOTARY): a downloaded copy is still refused by Gatekeeper" >&2
	else
		echo "Signed ad hoc: it installs on this computer, and a downloaded copy is refused (MAC_SIGN, MAC_INSTALLER_SIGN, MAC_NOTARY)" >&2
	fi
	mv "$pkg" "$DIST/"
	echo "$DIST/${pkg##*/}"
}

build_windows() {
	local stage="$WORK/win" arch goarch file
	mkdir -p "$stage/out"
	chmod a+rwx "$stage/out" # the image runs Inno Setup as a user of its own, which writes the setups here
	if [ -f "$WORK/icon-square.png" ]; then
		make_ico "$stage/icon.ico"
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
			/Qp "/DArch=$arch" "/DVersion=$VERSION" "/DFileVersion=$FILE_VERSION" "/DStage=$arch" "/DStem=$FILE" \
			"/DFirstArgs=$FIRST" "/DFirstTitle=$APP_NAME" webapps-shell.iss
	done
	for file in "$stage"/out/*.exe; do
		cp "$file" "$DIST/"
		echo "$DIST/${file##*/}"
	done
}

build_linux() {
	local arch ROOT_OWNED=(--uid 0 --gid 0) # the payload's files as root's: bsdtar's words, and GNU tar's
	if tar --version 2>/dev/null | grep -q GNU; then ROOT_OWNED=(--owner=0 --group=0 --numeric-owner); fi
	if [ -f "$WORK/icon-square.png" ]; then png "$WORK/icon-square.png" 256 "$WORK/icon-256.png"; else cp "$ICONS/icon-256.png" "$WORK/"; fi
	for arch in amd64 arm64; do
		say "Linux $arch: the self-extracting installer of $NAME"
		local payload="$WORK/linux-$arch" run="$DIST/$FILE-$FILE_VERSION-linux-$arch.run"
		mkdir -p "$payload"
		gobuild linux "$arch" "$payload/webapps-shell"
		cp "$WORK/icon-256.png" "$payload/icon.png"
		ship "$payload"
		fill "$HERE/linux/installer.sh" "$run" "VERSION=$VERSION" "ARCH=$arch" "NAME=$NAME" "FILE=$FILE" \
			"FILE_VERSION=$FILE_VERSION" "OPEN=$OPEN" "CARRIES=$CARRIES"
		(cd "$payload" && COPYFILE_DISABLE=1 tar -czf - --no-xattrs "${ROOT_OWNED[@]}" ./*) >>"$run"
		chmod 755 "$run"
		echo "$run"
	done
}

# The Windows and Linux icons, kept in ICONS for a build without sips.
build_icons() {
	mkdir -p "$ICONS"
	make_ico "$ICONS/icon.ico"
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
