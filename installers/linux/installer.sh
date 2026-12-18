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
	--dir)
		[ "$#" -gt 1 ] && [ -n "$2" ] || { echo "A folder is required after --dir." >&2; exit 2; }
		DIR="$2"; shift ;;
	--dir=) echo "A folder is required after --dir." >&2; exit 2 ;;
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
		printf '%s\n' "$2"
		return
	fi
	printf '%s [%s] ' "$1" "$2" >&2
	read -r answer || answer=""
	printf '%s\n' "${answer:-$2}"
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

# The managed command must appear once in the main section, never just in a desktop action.
own_desktop() {
	[ -f "$DESKTOP" ] && [ ! -L "$DESKTOP" ] || return 1
	EXPECTED="Exec=$(desktop_quote "$DIR/webapps-shell") $OPEN %u" awk '
		{ sub(/^[[:space:]]+/, ""); sub(/[[:space:]]+$/, "") }
		/^\[/ { main = ($0 == "[Desktop Entry]"); sections += main }
		main && /^Exec[[:space:]]*=/ { commands++; if ($0 == ENVIRON["EXPECTED"]) matches++ }
		END { exit !(sections == 1 && commands == 1 && matches == 1) }
	' "$DESKTOP"
}

mime_entry() {
	cat <<'EOF_MIME'
<?xml version="1.0" encoding="UTF-8"?>
<mime-info xmlns="http://www.freedesktop.org/standards/shared-mime-info">
  <mime-type type="application/x-webapp">
    <comment>WebApps app</comment>
    <glob pattern="*.webapp"/>
  </mime-type>
</mime-info>
EOF_MIME
}

# The type name alone doesn't establish ownership of a shared XML file.
own_mime() {
	[ -f "$MIME" ] && [ ! -L "$MIME" ] && mime_entry | cmp -s - "$MIME"
}

fail() { echo "$*" >&2; exit 1; }

check_menu() {
	if [ -e "$LINK" ] || [ -L "$LINK" ]; then
		[ -L "$LINK" ] && [ "$(readlink "$LINK")" = "$DIR/webapps-shell" ] || fail "Another program already uses $LINK."
	fi
	if [ -L "$DESKTOP" ] || [ -L "$MIME" ] ||
		{ [ -e "$DESKTOP" ] && ! own_desktop; } ||
		{ [ -e "$MIME" ] && ! own_mime; }; then
		fail "A menu entry for WebApps already exists. Update that installation instead."
	fi
}

# Installer-owned destinations only. Never follow a launcher to choose the root.
check_root() {
	case "$DIR" in /*) ;; *) DIR="$PWD/$DIR" ;; esac
	case "$DIR" in *'
'*) fail "Pick a folder without line breaks." ;; esac
	[ ! -L "$DIR" ] || fail "The installation folder is a link."
	if [ -d "$DIR" ]; then
		[ ! -L "$DIR/.webapps-install" ] || fail "The installation receipt is a link."
		DIR="$(cd "$DIR" && pwd -P)"
		# A new installation may have published only its journal. Recovery
		# validates its path before touching any files.
		if [ -e "$DIR/.webapps-install" ]; then
			[ -f "$DIR/.webapps-install" ] && [ "$(cat "$DIR/.webapps-install")" = "$DIR" ] ||
				fail "Choose an empty folder or an existing WebApps installation."
		elif [ -n "$(find "$DIR" -mindepth 1 -maxdepth 1 ! -name .webapps-update -print -quit)" ] ||
			{ [ -e "$DIR/.webapps-update" ] && [ ! -f "$DIR/.webapps-update/fresh" ]; }; then
			fail "Choose an empty folder or an existing WebApps installation."
		fi
	fi
	for f in "$DIR/.webapps-update" "$DIR/webapps-shell" "$DIR/icon.png" "$DIR/uninstall.sh" "$DIR/.webapps-install" "$DIR/carried-files" "$DIR/apps" "$DESKTOP" "$MIME"; do
		[ ! -L "$f" ] || fail "Refusing to follow $f."
	done
}

# Check both trees before an upgrade. Uninstall may leave unrelated files behind.
check_carried() (
	DIR=$1
	if [ ! -d "$DIR/apps" ]; then
		[ ! -e "$DIR/apps" ] && [ ! -e "$DIR/carried-files" ] || fail "Incomplete carried app."
		return 0
	fi
	if [ ! -f "$DIR/carried-files" ]; then
		# A plain WebApps installation owns nothing in a later apps folder.
		[ "$MODE" = do_uninstall ] && return 0
		fail "The existing apps folder has no WebApps receipt."
	fi
	[ -z "$(find "$DIR/apps" -type l -print -quit)" ] || fail "The apps folder contains a link."
	(
		cd "$DIR/apps"
		if [ "$MODE" = do_install ]; then
			# Staging creates a directory only to hold a file, so no empty leaf is ours.
			unexpected="$(find . \( -type d -empty -o ! -type d ! -type f \) -print -quit)"
			[ -z "$unexpected" ] && [ "$(find . -type f -print | wc -l)" -eq "$(sort -u "$DIR/carried-files" | wc -l)" ] ||
				fail "Move unrecognized files or folders out of $DIR/apps before updating."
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
	)
)

remove_carried() {
	check_carried "$DIR"
	[ -f "$DIR/carried-files" ] || return 0
	(
		cd "$DIR/apps"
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

# The desktop and MIME entries can be on a different filesystem. Publish
# each by a local rename, keeping both versions in the journal for recovery.
publish_file() (
	adjacent="$(mktemp "$2.XXXXXX")"
	trap 'rm -f "$adjacent"' EXIT
	cp -p "$1" "$adjacent"
	mv -T "$adjacent" "$2"
)

restore_file() {
	[ ! -L "$2" ] || fail "Refusing to follow $2."
	if [ -e "$2" ]; then
		if [ -f "$tx/old/$1" ] && cmp -s "$tx/old/$1" "$2"; then return; fi
		cmp -s "$tx/new/$1" "$2" || fail "Move the changed $2 before recovering."
	fi
	if [ -f "$tx/old/$1" ]; then
		publish_file "$tx/old/$1" "$2"
	else
		rm -f "$2"
	fi
}

menu_paths() { printf '%s\n' "$DESKTOP" "$MIME" "$LINK"; }

# A failed or interrupted update has either saved some old entries, or saved
# them all and begun publishing. Undo publication before restoring the originals.
# Restore the executable last, so it never starts against a half-installed tree.
recover_update() {
	[ -e "$tx" ] || return 0
	[ ! -L "$tx" ] && [ ! -L "$tx/old" ] && [ ! -L "$tx/new" ] &&
		[ -f "$tx/path" ] && [ ! -L "$tx/path" ] && [ "$(cat "$tx/path")" = "$DIR" ] ||
		fail "Unrecognized upgrade folder at $tx."
	if [ -f "$tx/publishing" ]; then
		for item in webapps-shell icon.png uninstall.sh apps carried-files; do
			if [ -e "$DIR/$item" ]; then
				[ ! -e "$tx/new/$item" ] || fail "Move the unexpected $DIR/$item before recovering."
				mv -T "$DIR/$item" "$tx/new/$item"
			fi
		done
		if [ -f "$tx/menu-paths" ]; then
			menu_paths | cmp -s - "$tx/menu-paths" || fail "Use the original home and desktop folders to recover the installation."
			restore_file desktop "$DESKTOP"
			restore_file mime "$MIME"
			if [ -f "$tx/add-link" ] && [ -L "$LINK" ] && [ "$(readlink "$LINK")" = "$DIR/webapps-shell" ]; then
				rm "$LINK"
			fi
		fi
		if [ -f "$tx/fresh" ] && [ -f "$DIR/.webapps-install" ]; then
			cmp -s "$tx/path" "$DIR/.webapps-install" || fail "The installation receipt changed."
			rm "$DIR/.webapps-install"
		fi
		rm "$tx/publishing"
	fi
	for item in apps carried-files icon.png uninstall.sh webapps-shell; do
		if [ -e "$tx/old/$item" ]; then
			[ ! -e "$DIR/$item" ] && [ ! -L "$tx/old/$item" ] || fail "Cannot restore $DIR/$item."
			mv -T "$tx/old/$item" "$DIR/$item"
		fi
	done
	finish_update
}

finish_update() {
	# A single rename commits the transaction, even if cleanup is interrupted.
	retired="$(mktemp -d "$DIR/.retired.XXXXXX")"
	mv -T "$tx" "$retired"
	rm -rf "$retired"
}

lock_install() {
	exec 9<"$DIR"
	flock -n 9 || fail "Another installation is in progress."
	tx="$DIR/.webapps-update"
	recover_update
}

do_uninstall() {
	step "Uninstall $NAME"
	if [ "$(basename "$0")" = uninstall.sh ]; then
		DIR="$(cd "$(dirname "$0")" && pwd)"
	fi
	check_root
	if [ -d "$DIR" ]; then lock_install; fi
	if [ ! -f "$DIR/.webapps-install" ]; then
		echo "$NAME isn't installed for this user (nothing at $DIR or $DESKTOP)."
		exit 0
	fi
	echo "This removes:"
	echo "  $DIR"
	echo "  $LINK"
	echo "  $DESKTOP"
	echo "Your data in $DATA, with its apps, is kept."
	confirm "Remove $NAME?" || { echo "Nothing removed."; exit 1; }
	remove_carried
	if own_desktop; then rm -f "$DESKTOP"; fi
	if own_mime; then rm -f "$MIME"; fi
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
	echo "$NAME opens in its own window when possible. Otherwise, it opens in your default browser at a local address."

	step "2. Where"
	DIR="$(ask "Install the program in" "$DIR")"
	check_root
	[ -e "$DIR/.webapps-update" ] || check_menu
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
	mkdir -p "$DIR" "$APPS_DIR" "$BIN_DIR" "$MIME_DIR/packages"
	DIR="$(cd "$DIR" && pwd -P)"
	lock_install
	# The prompt or recovery of an older update may have changed these files.
	check_menu
	check_carried "$DIR"
	for file in webapps-shell icon.png uninstall.sh; do
		[ ! -e "$DIR/$file" ] || [ -f "$DIR/$file" ] || fail "Unexpected $DIR/$file."
	done
	# Stage on the destination filesystem. Before moving any installed
	# files, a failed preparation only needs to discard its own journal.
	mkdir -m 700 "$tx"
	trap 'rm -rf "$tx"' EXIT
	trap 'exit 1' HUP INT TERM
	printf '%s\n' "$DIR" >"$tx/path"
	if [ ! -f "$DIR/.webapps-install" ]; then touch "$tx/fresh"; fi
	mkdir "$tx/old" "$tx/new"
	line="$(awk '/^__PAYLOAD__$/ { print NR + 1; exit }' "$0")"
	tail -n +"$line" "$0" | tar -xzf - -C "$tx/new"
	check_carried "$tx/new"
	[ -f "$tx/new/icon.png" ] || fail "Missing icon."
	sed '/^__PAYLOAD__$/q' "$0" >"$tx/new/uninstall.sh"
	chmod 755 "$tx/new/webapps-shell" "$tx/new/uninstall.sh"

	if [ -f "$tx/fresh" ]; then cp "$tx/path" "$tx/new/.webapps-install"; fi
	menu_paths >"$tx/menu-paths"
	if [ ! -L "$LINK" ]; then touch "$tx/add-link"; fi
	menu_name="$NAME"
	if [ -f "$DESKTOP" ]; then
		cp -p "$DESKTOP" "$tx/old/desktop"
		menu_name="$(awk '/^Name=/ { print substr($0, 6); exit }' "$DESKTOP")"
	fi
	if [ -f "$MIME" ]; then cp -p "$MIME" "$tx/old/mime"; fi
	cat >"$tx/new/desktop" <<EOF_DESKTOP
[Desktop Entry]
Type=Application
Version=1.0
Name=${menu_name:-$NAME}
Comment=Open your web apps on this computer
Exec=$(desktop_quote "$DIR/webapps-shell") $OPEN %u
Icon=$DIR/icon.png
Terminal=false
Categories=Utility;
MimeType=application/x-webapp;x-scheme-handler/webapps;
EOF_DESKTOP
	mime_entry >"$tx/new/mime"
	chmod 644 "$tx/new/desktop" "$tx/new/mime"
	trap 'recover_update' EXIT
	for item in webapps-shell icon.png uninstall.sh apps carried-files; do
		if [ -e "$DIR/$item" ]; then mv -T "$DIR/$item" "$tx/old/$item"; fi
	done
	touch "$tx/publishing"
	if [ -f "$tx/fresh" ]; then mv -T "$tx/new/.webapps-install" "$DIR/.webapps-install"; fi
	for item in icon.png uninstall.sh apps carried-files; do
		if [ -e "$tx/new/$item" ]; then mv -T "$tx/new/$item" "$DIR/$item"; fi
	done
	publish_file "$tx/new/desktop" "$DESKTOP"
	publish_file "$tx/new/mime" "$MIME"
	if [ -f "$tx/add-link" ]; then ln -sT "$DIR/webapps-shell" "$LINK"; fi
	mv -T "$tx/new/webapps-shell" "$DIR/webapps-shell"
	finish_update
	trap - EXIT HUP INT TERM
	echo "  program  $DIR/webapps-shell"
	echo "  link     $LINK"
	echo "  menu     $DESKTOP"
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

if [ "$MODE" = do_install ]; then do_install; else do_uninstall; fi
exit 0
__PAYLOAD__
