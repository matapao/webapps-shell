"""Assemble the pinned Electron distribution with just the WebApps launcher."""

import hashlib
import json
import mmap
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import sys
import zipfile

HERE = Path(__file__).resolve().parent
HASHES = {name: digest for digest, name in
          (line.split() for line in (HERE / "SHA256SUMS").read_text().splitlines())}


def run(*args):
    subprocess.run(args, check=True)


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def archive(work, platform, arch):
    name, = (n for n in HASHES if n.endswith(f"-{platform}-{arch}.zip"))
    if "ELECTRON_CACHE" in os.environ:
        path = Path(os.environ["ELECTRON_CACHE"]) / name
    else:
        path = work / name
        release = name.split("-")[1]
        run("curl", "-fsSL", "--proto", "=https", "--proto-redir", "=https", "-o", path,
            f"https://github.com/electron/electron/releases/download/{release}/{name}")
    if digest(path) != HASHES[name]:
        raise SystemExit(f"Wrong SHA-256 for {name}")
    return path


def harden(binary):
    # Electron fuse wire v1. Fail closed if the pinned release changes its
    # layout or defaults. Disable RunAsNode, NODE_OPTIONS, CLI debugging and
    # extra file: privileges. Keep the Wasm trap handler.
    header = b"dL7pKGdnNz796PbbjQWNKmHXBZaB9tsX\x01\x09"
    original = header + b"101100011"
    with binary.open("r+b") as f, mmap.mmap(f.fileno(), 0) as data:
        start = data.find(original)
        if start < 0 or data.find(header) != data.rfind(header):
            raise SystemExit(f"Unexpected Electron fuse wire in {binary}")
        data[start + len(header):start + len(original)] = b"000000001"


def launcher(resources, version):
    (resources / "default_app.asar").unlink()
    target = resources / "app"
    target.mkdir()
    manifest = dict(name="webapps-desktop", productName="WebApps", version=version, main="main.cjs")
    (target / "package.json").write_text(json.dumps(manifest) + "\n")
    for name in ("main.cjs", "policy.cjs"):
        shutil.copyfile(HERE / name, target / name)


def windows(stage, arch, version):
    target = stage / "desktop"
    with zipfile.ZipFile(archive(stage, "win32", arch)) as z:
        z.extractall(target)
    harden(target / "electron.exe")
    for suffix in (".exe", "_wer.dll"):
        (target / ("electron" + suffix)).rename(target / ("WebApps" + suffix))
    launcher(target / "resources", version)
    with (stage / "desktop-files").open("w", encoding="utf-8") as out:
        for path in sorted(target.rglob("*")):
            if path.is_file():
                print(digest(path), path.relative_to(target).as_posix(), sep="  ", file=out)


def macos(app, work, version):
    for arch in ("arm64", "x64"):
        run("ditto", "-x", "-k", archive(work, "darwin", arch), work / arch)
        harden(work / arch / "Electron.app/Contents/Frameworks/Electron Framework.framework/Versions/A/Electron Framework")
    (work / "arm64/Electron.app").rename(app)
    other = work / "x64/Electron.app"
    # All executables in the pinned distribution are Mach-O. The V8 startup
    # snapshots have architecture-specific names, so keep both.
    for path in app.rglob("*"):
        if path.is_symlink() or not path.is_file():
            continue
        if path.stat().st_mode & 0o111:
            run("lipo", "-create", path, other / path.relative_to(app), "-output", path)
        elif path.name == "v8_context_snapshot.arm64.bin":
            intel = path.with_name("v8_context_snapshot.x86_64.bin")
            shutil.copyfile(other / intel.relative_to(app), intel)
    contents = app / "Contents"
    resources = contents / "Resources"
    launcher(resources, version)
    (resources / "electron.icns").unlink()
    for name in ("LICENSE", "LICENSES.chromium.html"):
        shutil.copyfile(work / "arm64" / name, resources / name)
    template = plistlib.loads((work / "Info.plist").read_bytes())
    for bundle in [app, *(contents / "Frameworks").glob("Electron Helper*.app")]:
        plist = bundle / "Contents/Info.plist"
        info = plistlib.loads(plist.read_bytes())
        binary = bundle / "Contents/MacOS" / info.get("CFBundleExecutable", bundle.stem)
        name = binary.name.replace("Electron", app.stem)
        binary.rename(binary.with_name(name))
        if bundle == app:
            minimum = info["LSMinimumSystemVersion"]
            info.update(template)
            info["LSMinimumSystemVersion"] = max(minimum, template["LSMinimumSystemVersion"],
                                                 key=lambda v: tuple(map(int, v.split("."))))
            for key in ("LSUIElement", "OSAAppletShowStartupScreen", "ElectronAsarIntegrity"):
                info.pop(key, None)
        else:
            suffix = name.partition("(")[2].rstrip(")").lower()
            info["CFBundleIdentifier"] = template["CFBundleIdentifier"] + ".helper" + ("." + suffix if suffix else "")
        info.update(CFBundleExecutable=name, CFBundleName=name, CFBundleDisplayName=name)
        plist.write_bytes(plistlib.dumps(info))
        if bundle != app:
            bundle.rename(bundle.with_name(name + ".app"))


if __name__ == "__main__":
    platform, destination, extra, version = sys.argv[1:]
    if platform == "win32":
        windows(Path(destination), extra, version)
    elif platform == "darwin":
        macos(Path(destination), Path(extra), version)
    else:
        raise SystemExit("Unsupported desktop platform")
