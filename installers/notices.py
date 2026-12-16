"""Write internal/shell/page/notices.txt: the licenses of the parts of WebApps made by others.

The program is built into every installer and serves this file (/shell/notices.txt), so each copy of it carries
the license and NOTICE files of Go and of every module compiled into it, for any system it is built for.

    python3 -I installers/notices.py            write it
    python3 -I installers/notices.py --check    fail if it isn't as it would be written
"""

from pathlib import Path
import os
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "internal/shell/page/notices.txt"
TARGETS = [(os_, arch) for os_ in ("darwin", "linux", "windows") for arch in ("amd64", "arm64")]
KINDS = ("LICENSE", "LICENCE", "COPYING", "NOTICE", "PATENTS")
RULE = "=" * 80


def go(*args, **env):
    run_env = dict(os.environ, CGO_ENABLED="0", GOFLAGS="-mod=readonly", **env)
    return subprocess.run(["go", *args], cwd=ROOT, env=run_env, check=True, capture_output=True, text=True).stdout


def modules():
    """Every module compiled into the program for any target: path -> (version, folder)."""
    found = {}
    for goos, goarch in TARGETS:
        listed = go("list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}",
                    ".", GOOS=goos, GOARCH=goarch)
        for line in listed.splitlines():
            if line:
                path, version, folder = line.split(" ", 2)
                found[path] = (version, Path(folder))
    return dict(sorted(found.items()))


def texts(folder):
    """The license and notice files at a module's root, by name."""
    names = sorted(p.name for p in folder.iterdir() if p.is_file() and p.name.upper().startswith(KINDS))
    if not names:
        raise SystemExit(f"no license file in {folder}")
    return [(name, (folder / name).read_text(encoding="utf-8").strip()) for name in names]


def section(title, files):
    lines = [RULE, title]
    for name, text in files:
        lines += ["", f"--- {name} ---", "", text]
    return "\n".join(lines) + "\n\n"


def render():
    head = ("Licenses of the parts of WebApps made by others\n\n"
            "WebApps itself is under the MIT License (/shell/license.html). Its program is built with Go and includes\n"
            "the modules below, each under its own license, as their authors publish them, with their NOTICE files.\n"
            "Each is provided without warranty, as its license says. Every module is named on a line of its own:\n"
            "\"Module: <path> <version>\". The source of each is public at that version: https://pkg.go.dev/<path>@<version>,\n"
            "and Go's at https://go.dev/dl/. WebApps' own source is at https://github.com/matapao/webapps-shell.\n\n")
    goroot = Path(go("env", "GOROOT").strip())
    body = section("Go: its standard library and runtime", [(n, t) for n, t in texts(goroot) if n in ("LICENSE", "PATENTS")])
    for path, (version, folder) in modules().items():
        body += section(f"Module: {path} {version}", texts(folder))
    return head + body


def main():
    text = render()
    if sys.argv[1:] == ["--check"]:
        if not OUT.exists() or OUT.read_text(encoding="utf-8") != text:
            raise SystemExit(f"{OUT.relative_to(ROOT)} is not current: run python3 -I installers/notices.py")
        return
    if sys.argv[1:]:
        raise SystemExit(__doc__)
    OUT.write_text(text, encoding="utf-8")
    print(OUT.relative_to(ROOT))


if __name__ == "__main__":
    main()
