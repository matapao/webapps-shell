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

fail() { echo "$*" >&2; exit 1; }

# Installer-owned destinations only. Never follow a launcher to choose the root.
check_root() {
	case "$DIR" in /*) ;; *) DIR="$PWD/$DIR" ;; esac
	case "$DIR" in *'
'*) fail "Pick a folder without line breaks." ;; esac
	[ ! -L "$DIR" ] || fail "The installation folder is a link."
	if [ -d "$DIR" ]; then
		DIR="$(cd "$DIR" && pwd -P)"
		if [ -n "$(find "$DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
			[ -f "$DIR/.webapps-install" ] && [ "$(cat "$DIR/.webapps-install")" = "$DIR" ] ||
				fail "Choose an empty folder or an existing WebApps installation."
		fi
	fi
	for f in "$DIR/webapps-shell" "$DIR/icon.png" "$DIR/uninstall.sh" "$DIR/.webapps-install" "$DIR/carried-files" "$DIR/apps" "$DESKTOP" "$MIME"; do
		[ ! -L "$f" ] || fail "Refusing to follow $f."
	done
}

# Only the files in this installation's receipt are removable. Leave other files and nonempty folders alone.
remove_carried() {
	[ -d "$DIR/apps" ] || return 0
	if [ ! -f "$DIR/carried-files" ]; then
		# A plain WebApps installation owns nothing in a later apps folder.
		[ "$MODE" = do_uninstall ] && return 0
		fail "The existing apps folder has no WebApps receipt."
	fi
	[ -z "$(find "$DIR/apps" -type l -print -quit)" ] || fail "The apps folder contains a link."
	(
		cd "$DIR/apps"
		if [ "$MODE" = do_install ]; then
			# Check for extra or missing files before removing anything on update.
			[ "$(find . ! -type d -print | wc -l)" -eq "$(wc -l <"$DIR/carried-files")" ] ||
				fail "Move unrecognized files out of $DIR/apps before updating."
		fi
		while IFS= read -r entry; do
			file=${entry#*  }
			case "/$file/" in *'/../'*|*'/./'*|*'//'*) fail "Invalid app receipt." ;; esac
			if [ ! -f "./$file" ]; then
				[ "$MODE" = do_uninstall ] && continue
				fail "A file in the app receipt is missing."
			fi
			[ "$(sha256sum -- "$file")" = "$entry" ] || fail "A carried file changed. Move it before continuing."
		done <"$DIR/carried-files"
		while IFS= read -r entry; do
			file=${entry#*  }
			rm -f -- "./$file"
			while [ "${file%/*}" != "$file" ]; do
				file=${file%/*}
				rmdir -- "./$file" 2>/dev/null || break
			done
		done <"$DIR/carried-files"
	)
	rmdir "$DIR/apps" 2>/dev/null || true
	rm -f "$DIR/carried-files"
}

stop_installed() {
	for exe in /proc/[0-9]*/exe; do
		[ "$exe" -ef "$DIR/webapps-shell" ] || continue
		pid=${exe%/exe}
		kill -TERM "${pid##*/}" 2>/dev/null || true
		tries=0
		while [ "$exe" -ef "$DIR/webapps-shell" ]; do
			[ "$tries" -lt 50 ] || fail "Quit this copy of $NAME and try again."
			sleep 0.1
			tries=$((tries + 1))
		done
	done
}

do_uninstall() {
	step "Uninstall $NAME"
	if [ "$(basename "$0")" = uninstall.sh ]; then
		DIR="$(cd "$(dirname "$0")" && pwd)"
	fi
	check_root
	if [ ! -f "$DIR/.webapps-install" ]; then
		echo "$NAME isn't installed for this user (nothing at $DIR or $DESKTOP)."
		exit 0
	fi
	echo "This removes:"
	echo "  $DIR"
	echo "  $LINK"
	echo "  $DESKTOP"
	echo "It stops $NAME first if it is running. Your data in $DATA, with its apps, is kept."
	confirm "Remove $NAME?" || { echo "Nothing removed."; exit 1; }
	stop_installed
	remove_carried
	if [ -f "$DESKTOP" ] && grep -Fxq "Exec=$(desktop_quote "$DIR/webapps-shell") $OPEN %u" "$DESKTOP"; then rm -f "$DESKTOP"; fi
	if [ -f "$MIME" ] && grep -Fq 'type="application/x-webapp"' "$MIME"; then rm -f "$MIME"; fi
	if command -v update-mime-database >/dev/null; then update-mime-database "$MIME_DIR" >/dev/null 2>&1 || true; fi
	if [ -L "$LINK" ] && [ "$(readlink "$LINK")" = "$DIR/webapps-shell" ]; then rm -f "$LINK"; fi
	rm -f "$DIR/.webapps-install"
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
	check_root
	if [ -e "$LINK" ] || [ -L "$LINK" ]; then
		[ -L "$LINK" ] && [ "$(readlink "$LINK")" = "$DIR/webapps-shell" ] || fail "Another program already uses $LINK."
	fi
	if { [ -e "$DESKTOP" ] && ! grep -Fxq "Exec=$(desktop_quote "$DIR/webapps-shell") $OPEN %u" "$DESKTOP"; } ||
		{ [ -e "$MIME" ] && ! grep -Fq 'type="application/x-webapp"' "$MIME"; }; then
		fail "A menu entry for WebApps already exists. Update that installation instead."
	fi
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
	DIR="$(cd "$DIR" && pwd -P)"
	remove_carried
	[ ! -e "$DIR/apps" ] || fail "Move the remaining files in $DIR/apps before updating."
	printf '%s\n' "$DIR" >"$DIR/.webapps-install"
	new="$(mktemp "$DIR/.webapps.XXXXXX")"
	cp "$tmp/webapps-shell" "$new"
	chmod 755 "$new"
	mv -f "$new" "$DIR/webapps-shell"
	cp "$tmp/icon.png" "$DIR/icon.png"
	if [ -d "$tmp/apps" ]; then cp -R "$tmp/apps" "$tmp/carried-files" "$DIR/"; fi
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
	echo "To uninstall: sh \"$DIR/uninstall.sh\" --uninstall"
}

"$MODE"
exit 0
__PAYLOAD__
