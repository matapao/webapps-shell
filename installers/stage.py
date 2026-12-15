"""Take one clean snapshot of an app for every installer target."""

import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import sys


def check_part(part):
    # A portable filename, also safe in a one-file-per-line receipt.
    if (re.search(r'[\x00-\x1f<>:"/\\|?*]', part) or part.endswith((".", " "))
            or re.match(r"(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\.|$)", part)):
        raise ValueError(f"unsupported installer file name {part!r}")


def stage(source, target):
    if source.is_symlink() or not source.is_dir():
        raise ValueError("APP must be an app folder, not a link")
    # Stage before inspecting the manifest. Never reopen the original tree for a later target.
    files = target / "files"
    files.mkdir()
    seen = set()
    receipt = []
    for root, dirs, names, fd in os.fwalk(source):
        dirs[:] = [d for d in dirs if not d.startswith(".") and d not in ("__MACOSX", "node_modules")]
        for part in dirs + [n for n in names if not n.startswith(".")]:
            check_part(part)
            mode = os.stat(part, dir_fd=fd, follow_symlinks=False).st_mode
            rel = Path(root).relative_to(source) / part
            if str(rel).casefold() in seen:
                raise ValueError(f"duplicate installer path {rel}")
            seen.add(str(rel).casefold())
            if stat.S_ISDIR(mode):
                continue
            if not stat.S_ISREG(mode):
                raise ValueError(f"links and special files cannot be installed: {rel}")
            dst = files / rel
            dst.parent.mkdir(parents=True, exist_ok=True)
            with os.fdopen(os.open(part, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=fd), "rb") as src, dst.open("xb") as out:
                shutil.copyfileobj(src, out)
            receipt.append((hashlib.sha256(dst.read_bytes()).hexdigest(), rel))

    # Look at the top-level pairs before converting to a dict. A repeated key
    # would disappear, and the runtime also recognizes case variants.
    pairs = json.loads((files / "app.json").read_text(encoding="utf-8"), object_pairs_hook=tuple)
    if not isinstance(pairs, tuple):
        raise ValueError("app.json must be an object")
    for field in ("id", "version"):
        if [key for key, _ in pairs if key.casefold() == field] != [field]:
            raise ValueError(f"app.json needs exactly one {field!r} field, in lower case")
    manifest = dict(pairs)
    app, version = manifest["id"], manifest["version"]
    if not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,62}", app) or app in ("shell", "webapps-shell"):
        raise ValueError("invalid or reserved installer app id")
    check_part(app)
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._+-]{0,62}", version) or version.endswith("."):
        raise ValueError("invalid installer version")
    if not (files / "index.html").is_file():
        raise ValueError("the app needs an index.html")
    (target / "apps").mkdir()
    files.rename(target / "apps" / app)
    with (target / "carried-files").open("w", encoding="utf-8") as out:
        for digest, path in receipt:
            out.write(f"{digest}  {app}/{path}\n")
    print(app)
    print(version)


if __name__ == "__main__":
    stage(Path(sys.argv[1]), Path(sys.argv[2]))
