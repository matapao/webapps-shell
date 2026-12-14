#!/usr/bin/env bash
# Checks an installed webapps-shell: started on a data folder of its own, with an app installed in it, it serves the
# app's page on its own origin and its API answers with its token. Usage: installers/smoke.sh PROGRAM [ADDRESS]
# With SHIPPED=<an app's id>, the app is the one its installer carried, which the shell installs as it starts. With
# NAME, the person names the shell so, which renames what its installer made (its menu entry). DATA: the data folder
# (by default one of its own), to start it again on what an earlier check kept.
set -euo pipefail
bin="$1"
addr="${2:-127.0.0.1:4799}"
work="$(mktemp -d)"
pid=""
cleanup() {
	if [ -n "$pid" ]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT
request() { curl --max-time 10 --noproxy '*' "$@"; }
data="${DATA:-$work/data}" # DATA: a data folder to start it on again
app="${SHIPPED:-demo}" page='demo page'
if [ -z "${SHIPPED:-}" ]; then
	mkdir -p "$work/app"
	printf '{"id":"demo","name":"Demo","version":"1.0.0","icon":"icon.svg"}' >"$work/app/app.json"
	printf '<p>demo page</p>' >"$work/app/index.html"
	printf '<svg xmlns="http://www.w3.org/2000/svg"/>' >"$work/app/icon.svg"
	"$bin" install -data "$data" "$work/app"
else
	page='<html'
fi
"$bin" serve -data "$data" -addr "$addr" >"$work/serve.log" 2>&1 &
pid=$!
ready=0
for _ in $(seq 100); do
	kill -0 "$pid" || break
	if [ -s "$data/token" ] && request -fsS -o /dev/null "http://$addr/"; then ready=1; break; fi
	sleep 0.2
done
[ "$ready" = 1 ] || { echo "The smoke-test shell didn't start." >&2; exit 1; }
token="$(cat "$data/token")"
request -fsS -H "Authorization: Bearer $token" "http://$addr/shell/apps" | grep -q "\"$app\""
# Each app on an origin of its own, and none on the shell's.
request -fsS -H "Host: $app.localhost:${addr##*:}" "http://$addr/apps/$app/" | grep -q -i "$page"
if request -fs -o /dev/null "http://$addr/apps/$app/"; then
	echo "an app's page on the shell's origin" >&2
	exit 1
fi
request -fsS -H "Authorization: Bearer $token" "http://$addr/shell/runtimes" | grep -q 'claude-code'
if request -fs -o /dev/null "http://$addr/shell/apps"; then
	echo "the API answered without the token" >&2
	exit 1
fi
if [ -n "${NAME:-}" ]; then
	request -fsS -X PUT -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
		--data "{\"name\":\"$NAME\"}" "http://$addr/shell/name" | grep -q "\"$NAME\""
fi
if [ "$(uname -s)" = Linux ]; then
	# Check both desktop launches without actually opening a browser or contacting a catalogue.
	cat >"$work/xdg-open" <<'EOF'
#!/bin/sh
case "$1" in
	"http://$SMOKE_ADDR/#launch="*"&add=webapps%3Aexample") test "$SMOKE_LINK" = yes ;;
	"http://$SMOKE_ADDR/#launch="*) test "$SMOKE_LINK" = no ;;
	*) exit 1 ;;
esac
EOF
	chmod 700 "$work/xdg-open"
	export PATH="$work:$PATH" SMOKE_ADDR="$addr"
	SMOKE_LINK=no "$bin" open -data "$data" -addr "$addr"
	SMOKE_LINK=yes "$bin" open -data "$data" -addr "$addr" webapps:example
fi
echo "webapps-shell works, with $app: $bin"
