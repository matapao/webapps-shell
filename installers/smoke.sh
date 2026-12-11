#!/usr/bin/env bash
# Checks an installed webapps-shell: started on a data folder of its own, with an app installed in it, it serves the
# app's page on its own origin and its API answers with its token. Usage: installers/smoke.sh PROGRAM [ADDRESS]
set -euo pipefail
bin="$1"
addr="${2:-127.0.0.1:4799}"
work="$(mktemp -d)"
mkdir -p "$work/app"
printf '{"id":"demo","name":"Demo","version":"1.0.0","icon":"icon.svg"}' >"$work/app/app.json"
printf '<p>demo page</p>' >"$work/app/index.html"
printf '<svg xmlns="http://www.w3.org/2000/svg"/>' >"$work/app/icon.svg"
"$bin" install -data "$work/data" "$work/app"
"$bin" serve -data "$work/data" -addr "$addr" >"$work/serve.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
for _ in $(seq 100); do
	if [ -s "$work/data/token" ] && curl -fsS -o /dev/null "http://$addr/"; then break; fi
	sleep 0.2
done
token="$(cat "$work/data/token")"
curl -fsS -H "Authorization: Bearer $token" "http://$addr/shell/apps" | grep -q '"demo"'
# Each app on an origin of its own, and none on the shell's.
curl -fsS -H "Host: demo.localhost:${addr##*:}" "http://$addr/apps/demo/" | grep -q 'demo page'
if curl -fs -o /dev/null "http://$addr/apps/demo/"; then
	echo "an app's page on the shell's origin" >&2
	exit 1
fi
curl -fsS -H "Authorization: Bearer $token" "http://$addr/shell/runtimes" | grep -q 'claude-code'
if curl -fs -o /dev/null "http://$addr/shell/apps"; then
	echo "the API answered without the token" >&2
	exit 1
fi
echo "webapps-shell works: $bin"
