"""Check an installed program on its own loopback listener, without opening a browser."""

from http.client import HTTPConnection
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from threading import Event, Thread
from urllib.parse import urlsplit


def ready(child):
    # Only this child's post-bind log can authorize using the profile's token.
    # Keep draining the pipe so the server can always log during the checks.
    started = Event()
    address = []

    def read():
        for raw in child.stdout:
            line = raw.decode("utf-8", "replace")
            if not address:
                match = re.search(r'url=http://(127\.0\.0\.1:[1-9][0-9]*)/mcp\b', line)
                if match:
                    address.append(match[1])
                    started.set()
                else:
                    print(line.rstrip(), file=sys.stderr)
        started.set()

    Thread(target=read, daemon=True).start()
    if not started.wait(30) or not address or child.poll() is not None:
        raise SystemExit("The smoke-test shell did not start on its own port.")
    return address[0]


def check(program, work, data, app, child, addr):
    def request(path, *, auth=False, host=None, body=None, denied=False):
        if child.poll() is not None:
            raise SystemExit("The smoke-test shell stopped unexpectedly.")
        conn = HTTPConnection(addr, timeout=10)
        try:
            headers = {"Host": host or addr}
            if auth:
                headers["Authorization"] = "Bearer " + (data / "token").read_text().strip()
            if body is not None:
                headers["Content-Type"] = "application/json"
                conn.request("PUT", path, json.dumps(body), headers)
            else:
                conn.request("GET", path, headers=headers)
            response = conn.getresponse()
            if (denied and not 400 <= response.status < 500) or (not denied and response.status != 200):
                raise SystemExit(f"Unexpected HTTP {response.status} for {path}")
            return response.read()
        finally:
            conn.close()

    request("/")
    apps = json.loads(request("/shell/apps", auth=True))["apps"]
    page = urlsplit(next(a["url"] for a in apps if a["id"] == app))
    if not page.hostname.endswith(".localhost") or page.port != int(addr.split(":")[1]):
        raise SystemExit("The app has no separate origin on the test port.")
    expected = b"<html" if os.getenv("SHIPPED") else b"demo page"
    if expected not in request(page.path, host=page.netloc).lower():
        raise SystemExit("The app page did not load.")
    request(page.path, denied=True)
    if b"claude-code" not in request("/shell/runtimes", auth=True):
        raise SystemExit("Missing runtime")
    request("/shell/apps", denied=True)
    # Desktop and Browser use the same installed helper. Only the private
    # pipe gets a launch URL, which must work once on this exact listener.
    launch = subprocess.run([program, "open", "-desktop", "-data", data, "-addr", addr, "-app", app],
                            check=True, capture_output=True, text=True, timeout=30)
    match = re.fullmatch(re.escape("http://" + addr + "/#launch=") + "([0-9a-f]{64})&app=" + re.escape(app) + "\n",
                         launch.stdout)
    if not match:
        raise SystemExit("Invalid desktop launch response.")
    for status in (200, 401):
        conn = HTTPConnection(addr, timeout=10)
        try:
            conn.request("POST", "/shell/launch", headers={"Authorization": "Bearer " + match[1]})
            if conn.getresponse().status != status:
                raise SystemExit("The desktop ticket did not work exactly once.")
        finally:
            conn.close()
    name = os.getenv("NAME")
    if name:
        result = json.loads(request("/shell/name", auth=True, body={"name": name}))
        if result.get("error") or result.get("name") != name:
            raise SystemExit("The menu entry did not take its new name.")
    if sys.platform.startswith("linux"):
        # Check desktop launches without opening a browser or reading a catalogue.
        opener = work / "xdg-open"
        for link in ([], ["webapps:example"]):
            opener.write_text(f'''#!/bin/sh
test -z "$ANTHROPIC_API_KEY" && test "$BROWSER" = preferred || exit 1
linked={"yes" if link else "no"}
case "$1" in
    "http://{addr}/#launch="*"&add=webapps%3Aexample") test "$linked" = yes ;;
    "http://{addr}/#launch="*) test "$linked" = no ;;
    *) exit 1 ;;
esac
''')
            opener.chmod(0o700)
            env = dict(os.environ, PATH=str(work) + ":" + os.environ["PATH"],
                       BROWSER="preferred", ANTHROPIC_API_KEY="not-for-browser")
            subprocess.run([program, "open", "-browser", "-data", data, "-addr", addr, *link],
                           check=True, timeout=30, env=env)


def smoke(program, work, addr="127.0.0.1:0"):
    if not re.fullmatch(r"127\.0\.0\.1:[0-9]+", addr) or int(addr.split(":")[1]) == 8099:
        raise SystemExit("Use a private test port on 127.0.0.1.")
    os.environ.pop("WEBAPPS_SHELL_APPROVER_TOKEN", None)
    data = Path(os.getenv("DATA") or work / "data")
    app = os.getenv("SHIPPED") or "demo"
    if not os.getenv("SHIPPED"):
        folder = work / "app"
        folder.mkdir()
        (folder / "app.json").write_text('{"id":"demo","name":"Demo","version":"1.0.0","icon":"icon.svg"}')
        (folder / "index.html").write_text("<p>demo page</p>")
        (folder / "icon.svg").write_text('<svg xmlns="http://www.w3.org/2000/svg"/>')
        subprocess.run([program, "install", "-data", data, folder], check=True, timeout=30)

    child = subprocess.Popen([program, "serve", "-data", data, "-addr", addr],
                             stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    try:
        check(program, work, data, app, child, ready(child))
    finally:
        child.terminate()
        try:
            child.wait(timeout=15)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait(timeout=5)
            raise SystemExit("The smoke-test shell did not shut down in time.")
    print(f"webapps-shell works, with {app}: {program}")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        smoke(sys.argv[1], Path(tmp), *sys.argv[2:])
