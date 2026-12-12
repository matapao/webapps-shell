#!/bin/sh
# @NAME@ for Linux: a self-extracting installer for one user (no root), of WebApps, or of WebApps with an app.
# build.sh appends a gzipped tar (webapps-shell, icon.png and, for an app, apps/<its id>) after the __PAYLOAD__ line.
#
#   sh @FILE@-@FILE_VERSION@-linux-<arch>.run             install, step by step
#   sh @FILE@-@FILE_VERSION@-linux-<arch>.run --yes       install with the defaults, asking nothing
#   sh @FILE@-@FILE_VERSION@-linux-<arch>.run --dir DIR   install the program in DIR
#   sh @FILE@-@FILE_VERSION@-linux-<arch>.run --uninstall remove it again
set -eu

VERSION="@VERSION@"
ARCH="@ARCH@"
NAME="@NAME@"
OPEN="@OPEN@"
CARRIES="@CARRIES@" # the app an app's own installer carries, or nothing
# Whichever installer it is, WebApps is installed in one place, so an installer updates the WebApps already there.
DIR="$HOME/.local/opt/webapps-shell"
BIN_DIR="$HOME/.local/bin"
LINK="$BIN_DIR/webapps-shell"
APPS_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
DESKTOP="$APPS_DIR/webapps-shell.desktop"
MIME_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/mime"
MIME="$MIME_DIR/packages/webapps-shell.xml"
DATA="${XDG_CONFIG_HOME:-$HOME/.config}/webapps-shell"

YES=0
MODE=do_install
[ "$(basename "$0")" = uninstall.sh ] && MODE=do_uninstall
while [ $# -gt 0 ]; do
	case "$1" in
	--uninstall) MODE=do_uninstall ;;
	-y | --yes) YES=1 ;;
	--dir) DIR="$2"; shift ;;
	--dir=*) DIR="${1#--dir=}" ;;
	-h | --help) sed -n '2,8s/^# \{0,1\}//p' "$0"; exit 0 ;;
	*) echo "Unknown option: $1 (see --help)" >&2; exit 2 ;;
	esac
	shift
done

if [ "$(id -u)" = 0 ]; then
	echo "Run this as yourself, not as root: $NAME is installed for one user, in their home folder." >&2
	exit 1
fi

step() { printf '\n== %s ==\n' "$*"; }

# ask QUESTION DEFAULT: prints the answer (the default with --yes or without a terminal to ask on).
ask() {
	if [ "$YES" = 1 ]; then
		echo "$2"
		return
	fi
	printf '%s [%s] ' "$1" "$2" >&2
	read -r answer || answer=""
	echo "${answer:-$2}"
}

confirm() {
	case "$(ask "$1 (y/n)" y)" in
	y | Y | yes | Yes | YES) return 0 ;;
	*) return 1 ;;
	esac
}

# A path for a .desktop Exec line: quoted, with ", `, $ and \ escaped (Desktop Entry Specification).
desktop_quote() {
	printf '"%s"' "$(printf '%s' "$1" | sed 's/\\/\\\\\\\\/g; s/"/\\\\"/g; s/`/\\\\`/g; s/\$/\\\\$/g; s/%/%%/g')"
}

do_uninstall() {
	step "Uninstall $NAME"
	if [ "$(basename "$0")" = uninstall.sh ]; then
		DIR="$(cd "$(dirname "$0")" && pwd)"
	elif [ -L "$LINK" ]; then
		DIR="$(dirname "$(readlink "$LINK")")"
	fi
	if [ ! -e "$DIR/webapps-shell" ] && [ ! -e "$DESKTOP" ] && [ ! -L "$LINK" ]; then
		echo "$NAME isn't installed for this user (nothing at $DIR or $DESKTOP)."
		exit 0
	fi
	echo "This removes:"
	echo "  $DIR"
	echo "  $LINK"
	echo "  $DESKTOP"
	echo "It stops $NAME first if it is running. Your data in $DATA, with its apps, is kept."
	confirm "Remove $NAME?" || { echo "Nothing removed."; exit 1; }
	pkill -u "$(id -u)" -x webapps-shell 2>/dev/null || true
	rm -f "$DESKTOP" "$MIME"
	if command -v update-mime-database >/dev/null; then update-mime-database "$MIME_DIR" >/dev/null 2>&1 || true; fi
	if [ -L "$LINK" ]; then rm -f "$LINK"; fi
	rm -rf "$DIR/apps"
	rm -f "$DIR/webapps-shell" "$DIR/icon.png" "$DIR/uninstall.sh"
	rmdir "$DIR" 2>/dev/null || echo "Kept $DIR: it holds files the installer didn't put there."
	step "Done"
	echo "$NAME is removed. To remove your data too: rm -r \"$DATA\""
}

do_install() {
	case "$(uname -m)" in
	x86_64 | amd64) machine=amd64 ;;
	aarch64 | arm64) machine=arm64 ;;
	*) machine="$(uname -m)" ;;
	esac
	if [ "$machine" != "$ARCH" ]; then
		echo "This installer is for $ARCH computers; this one is $machine. Download the $machine installer." >&2
		exit 1
	fi

	step "1. Welcome"
	echo "This installs $NAME $VERSION for you ($(id -un)) only. No root, nothing starts at login."
	[ -z "$CARRIES" ] || echo "With $CARRIES, which $NAME adds to the apps it has as it starts. If $NAME is installed, it is updated."
	echo "Opening it starts $NAME on this computer only (127.0.0.1) and opens it in your browser."

	step "2. Where"
	DIR="$(ask "Install the program in" "$DIR")"
	case "$DIR" in /*) ;; *) DIR="$PWD/$DIR" ;; esac
	echo "It will add:"
	echo "  $DIR/                 the program (webapps-shell), its icon and what it carries"
	echo "  $LINK   a link to it, to run it as \"webapps-shell\""
	echo "  $DESKTOP"
	echo "                        the menu entry, which runs \"webapps-shell $OPEN\""
	echo "  $MIME"
	echo "                        .webapp files, which open with it, as webapps: links do"

	step "3. Confirm"
	confirm "Install $NAME?" || { echo "Nothing installed."; exit 1; }

	step "4. Installing"
	tmp="$(mktemp -d)"
	trap 'rm -rf "$tmp"' EXIT
	line="$(awk '/^__PAYLOAD__$/ { print NR + 1; exit }' "$0")"
	tail -n +"$line" "$0" | tar -xzf - -C "$tmp"
	mkdir -p "$DIR" "$APPS_DIR"
	cp "$tmp/webapps-shell" "$DIR/webapps-shell.new"
	chmod 755 "$DIR/webapps-shell.new"
	mv -f "$DIR/webapps-shell.new" "$DIR/webapps-shell"
	cp "$tmp/icon.png" "$DIR/icon.png"
	rm -rf "$DIR/apps"
	if [ -d "$tmp/apps" ]; then cp -R "$tmp/apps" "$DIR/apps"; fi
	sed '/^__PAYLOAD__$/q' "$0" >"$DIR/uninstall.sh"
	chmod 755 "$DIR/uninstall.sh"
	echo "  program  $DIR/webapps-shell"
	mkdir -p "$BIN_DIR"
	ln -sfn "$DIR/webapps-shell" "$LINK"
	echo "  link     $LINK"
	cat >"$DESKTOP" <<EOF_DESKTOP
[Desktop Entry]
Type=Application
Version=1.0
Name=$NAME
Comment=$NAME, in your browser
Exec=$(desktop_quote "$DIR/webapps-shell") $OPEN %u
Icon=$DIR/icon.png
Terminal=false
Categories=Utility;
MimeType=application/x-webapp;x-scheme-handler/webapps;
EOF_DESKTOP
	echo "  menu     $DESKTOP"
	# A .webapp file (an app's package) and a webapps: link (an app to install, on a site) open with WebApps.
	mkdir -p "$MIME_DIR/packages"
	cat >"$MIME" <<'EOF_MIME'
<?xml version="1.0" encoding="UTF-8"?>
<mime-info xmlns="http://www.freedesktop.org/standards/shared-mime-info">
  <mime-type type="application/x-webapp">
    <comment>WebApps app</comment>
    <glob pattern="*.webapp"/>
  </mime-type>
</mime-info>
EOF_MIME
	if command -v update-mime-database >/dev/null; then update-mime-database "$MIME_DIR" >/dev/null 2>&1 || true; fi
	if command -v xdg-mime >/dev/null; then
		xdg-mime default webapps-shell.desktop application/x-webapp x-scheme-handler/webapps 2>/dev/null || true
	fi
	if command -v update-desktop-database >/dev/null; then update-desktop-database "$APPS_DIR" >/dev/null 2>&1 || true; fi
	echo "  opens    .webapp files and webapps: links"

	step "5. Done"
	echo "$NAME is installed. Open it from your applications menu, or run: webapps-shell open"
	[ -z "$CARRIES" ] || echo "$CARRIES is in it: open $NAME, then $CARRIES."
	case ":$PATH:" in
	*":$BIN_DIR:"*) ;;
	*) echo "($BIN_DIR isn't on your PATH; run it as $LINK open, or add that folder to PATH.)" ;;
	esac
	echo "To uninstall: sh \"$DIR/uninstall.sh\" --uninstall  (or run this installer with --uninstall)"
}

"$MODE"
exit 0
__PAYLOAD__
