"""Offline installer checks for the build job."""

from contextlib import redirect_stderr, redirect_stdout
import hashlib
from io import StringIO
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, call, patch

import smoke
from stage import stage


class InstallerTests(unittest.TestCase):
    def test_staging_failure_never_publishes_a_partial_app(self):
        with TemporaryDirectory() as tmp, redirect_stdout(StringIO()):
            root = Path(tmp)
            app = root / "app"
            assets = app / "assets"
            assets.mkdir(parents=True)
            (app / "index.html").write_text('<script src="assets/ui.js"></script>')
            (app / "app.json").write_text('{"id":"demo","version":"1"}')
            (assets / "ui.js").write_bytes(b"x" * (2 << 20))
            assets.chmod(0)
            try:
                if os.access(assets, os.R_OK):
                    self.skipTest("the test user can read a mode 000 directory")
                with self.assertRaises(PermissionError):
                    stage(app, root)
                self.assertFalse((root / "carried-files").exists())
            finally:
                assets.chmod(0o700)

    def test_receipt_covers_every_byte(self):
        with TemporaryDirectory() as tmp, redirect_stdout(StringIO()):
            root = Path(tmp)
            app = root / "app"
            app.mkdir()
            (app / "index.html").write_bytes(b"x" * (2 << 20) + b"end")
            (app / "app.json").write_text('{"id":"demo","version":"1"}')
            stage(app, root)
            entries = (root / "carried-files").read_text().splitlines()
            self.assertCountEqual(entries, [
                f"{hashlib.sha256(f.read_bytes()).hexdigest()}  demo/{f.name}" for f in app.iterdir()
            ])

    def test_manifest_fields(self):
        valid = '"graph":{"id":"node"},"extensions":{"A":1,"a":2},"x-ß":1,"x-ss":2'
        for extra in ('"id":"second"', '"ID":"second"', '"Id":"second"',
                      '"version":"2"', '"VERSION":"2"', '"verſion":"2"',
                      '"editable":false,"Editable":true', '"https":[],"httpſ":[]',
                      '"graph":{"clients":{"api":{"url":"a","url":"b"}}}',
                      r'"extensions":[{"a":1,"\u0061":2}]', valid):
            with self.subTest(extra=extra), TemporaryDirectory() as tmp, redirect_stdout(StringIO()):
                root = Path(tmp)
                app = root / "app"
                app.mkdir()
                (app / "index.html").write_text("<html></html>")
                manifest = ('{"id":"first","version":"1",' + extra + '}').encode("utf-8")
                (app / "app.json").write_bytes(manifest)
                if extra == valid:
                    stage(app, root)
                    self.assertEqual((root / "apps" / "first" / "app.json").read_bytes(), manifest)
                else:
                    with self.assertRaises(ValueError):
                        stage(app, root)
                    self.assertFalse((root / "carried-files").exists())

    def test_no_request_on_bind_failure_and_shutdown_is_bounded(self):
        with TemporaryDirectory() as tmp, redirect_stderr(StringIO()):
            root = Path(tmp)
            (root / "token").write_text("fixture")
            child = Mock(stdout=[b"listen: address already in use"])
            child.wait.side_effect = [subprocess.TimeoutExpired("fixture", 15), 0]
            with patch.dict("os.environ", DATA=tmp, SHIPPED="demo"), \
                    patch.object(subprocess, "Popen", return_value=child), \
                    patch.object(smoke, "HTTPConnection") as request:
                with self.assertRaisesRegex(SystemExit, "did not shut down"):
                    smoke.smoke("fixture", root)
                request.assert_not_called()
                child.kill.assert_called_once()
                self.assertEqual(child.wait.call_args_list, [call(timeout=15), call(timeout=5)])

    def test_rename_refused_by_operating_system(self):
        with TemporaryDirectory() as tmp, patch.dict("os.environ", NAME="Office", SHIPPED=""):
            root = Path(tmp)
            (root / "token").write_text("fixture")
            with patch.object(smoke, "HTTPConnection") as request:
                responses = [
                    (200, b""), (200, b'{"apps":[{"id":"demo","url":"http://demo.localhost:4721/"}]}'),
                    (200, b"demo page"), (404, b""), (200, b"claude-code"), (401, b""),
                    (200, b'{"name":"Office","error":"rename failed"}'),
                ]
                request.return_value.getresponse.side_effect = [
                    Mock(status=status, read=Mock(return_value=body)) for status, body in responses
                ]
                with self.assertRaisesRegex(SystemExit, "menu entry"):
                    smoke.check("fixture", root, root, "demo", Mock(**{"poll.return_value": None}), "127.0.0.1:4721")

    # webapps-shell.exe is a command-line program: opened by the desktop, it shows a terminal.
    def test_windows_uses_one_launcher(self):
        script = Path(__file__).with_name("windows") / "webapps-shell.iss"
        setup = script.read_text(encoding="utf-8").split("[Code]", 1)[0].splitlines()
        self.assertIn("AppId=webapps-shell", setup)
        self.assertIn("UninstallLogMode=overwrite", setup)
        shortcut, = (line for line in setup if line.startswith("Name:"))
        finish, = (line for line in setup if line.startswith("Filename:"))
        for entry in (shortcut, finish):
            self.assertIn(r'Filename: "{app}\WebApps.exe"', entry)
        self.assertIn('Parameters: "open"', shortcut)
        self.assertIn("AfterInstall: PinShortcut", shortcut)
        self.assertIn('Parameters: "{#FirstArgs}"', finish)
        handlers = [line for line in setup if r"\shell\open\command" in line]
        self.assertEqual(len(handlers), 2)
        for entry in handlers:
            self.assertIn(r'ValueData: """{app}\WebApps.exe"" open ""%1"""', entry)
            self.assertIn("Check: Register", entry)
        self.assertFalse(any(r"\desktop" in line for line in setup if line.startswith("Source:")))

    @unittest.skipIf(os.name == "nt", "POSIX installer script")
    def test_macos_downloads(self):
        # Run the build with an isolated PATH. Neither a signing identity nor a Mac is needed.
        with TemporaryDirectory() as tmp:
            home = Path(tmp)
            tools, dist, app = home / "bin", home / "out", home / "demo"
            tools.mkdir()
            app.mkdir()
            (app / "app.json").write_text('{"id":"demo","version":"1"}')
            (app / "index.html").write_text("demo")
            (tools / "python3").symlink_to(sys.executable)
            for name in "awk bash cp dirname grep ln ls mkdir mktemp mv readlink rm sort tail".split():
                (tools / name).symlink_to(shutil.which(name))
            mock = tools / "mock"
            mock.write_text(r"""#!/bin/sh
set -eu
name=${0##*/}
echo "$name $*" >> "$HOME/log"
case "$name" in
    security) echo "Application ID"; echo "Installer ID" ;;
    otool) echo "minos 13.0" ;;
    osacompile) mkdir -p "$2/Contents/Resources" ;;
    lipo) : > "$3" ;;
    hdiutil)
        if [ "$1" = create ]; then
            while [ "$1" != -srcfolder ]; do shift; done
            test "$(ls -A "$2")" = "Applications
WebApps.app"
            test "$(readlink "$2/Applications")" = /Applications
            test -f "$2/WebApps.app/Contents/Helpers/webapps-shell"
            printf "disk image" > "$3"
        fi ;;
    pkgbuild)
        if [ "$1" = --root ]; then
            test ! -L "$2/Applications"
            test -f "$2/WebApps.app/Contents/Resources/apps/demo/app.json"
        fi ;;
    productbuild) for output do :; done; : > "$output" ;;
    xcrun)
        if [ "$1 $2" = "notarytool submit" ]; then
            printf '{"status":"%s"}' "${RESULT:-Accepted}"
            exit "${SUBMIT_EXIT:-0}"
        fi ;;
esac
""")
            mock.chmod(0o700)
            for name in ("go otool osacompile sips iconutil plutil xattr lipo codesign security hdiutil "
                         "pkgbuild productbuild xcrun spctl").split():
                (tools / name).symlink_to(mock)
            env = dict(PATH=str(tools), HOME=tmp, SRC=tmp, TMPDIR=tmp, DIST=str(dist))

            def build(expect=0, **options):
                (home / "log").write_text("")
                result = subprocess.run(["bash", Path(__file__).with_name("build.sh"), "macos"],
                                        env=dict(env, **options), capture_output=True, timeout=30)
                self.assertEqual(result.returncode, expect, result.stderr)
                return (home / "log").read_text()

            signed = dict(MAC_SIGN="Application ID", MAC_NOTARY="profile")
            build(2, MAC_NOTARY="profile")
            build(2, APP=str(app), **signed)
            build(1, RESULT="Invalid", **signed)
            self.assertEqual(list(dist.iterdir()), [])
            self.assertNotIn("security", build())
            image = dist / "WebApps.dmg"
            image.write_bytes(b"previous")
            build(1, SUBMIT_EXIT="1", **signed)
            self.assertEqual(image.read_bytes(), b"previous")
            log = build(**signed)
            self.assertEqual(image.read_bytes(), b"disk image")
            self.assertEqual([p.name for p in dist.iterdir()], ["WebApps.dmg"])
            self.assertIn("codesign --sign Application ID --timestamp", log)
            self.assertIn("xcrun stapler validate", log)
            self.assertIn("spctl --assess --type open --context context:primary-signature", log)
            self.assertNotIn("pkgbuild", log)
            log = build(APP=str(app), MAC_INSTALLER_SIGN="Installer ID", **signed)
            self.assertTrue((dist / "demo-1-macos-universal.pkg").is_file())
            self.assertIn("--sign Installer ID --timestamp", log)
            self.assertIn("spctl --assess --type install", log)
            self.assertNotIn("hdiutil", log)

    @unittest.skipIf(os.name == "nt", "POSIX installer script")
    def test_linux_keeps_other_mime_associations(self):
        with TemporaryDirectory() as tmp:
            home = Path(tmp).resolve()
            env = dict(HOME=str(home), PATH=f"{home}:/usr/bin:/bin")
            root = home / ".local/opt/webapps-shell"
            root.mkdir(parents=True)
            (root / ".webapps-install").write_text(str(root) + "\n")
            mime = home / ".local/share/mime/packages/webapps-shell.xml"
            mime.parent.mkdir(parents=True)
            custom = '<mime-info><mime-type type="application/x-webapp"/><mime-type type="text/plain"/></mime-info>'
            mime.write_text(custom)
            for name in ("flock", "update-mime-database"):
                (home / name).symlink_to("/usr/bin/true")
            script = Path(__file__).with_name("linux") / "installer.sh"
            result = subprocess.run(["sh", script, "--yes", "--uninstall"], env=env, capture_output=True, timeout=15)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse(root.exists())
            self.assertEqual(mime.read_text(), custom)

    @unittest.skipUnless(sys.platform.startswith("linux"), "Linux self-extracting installer")
    def test_linux_publication_failure(self):
        # A tiny local payload, an isolated home, and a failed last rename.
        with TemporaryDirectory() as tmp:
            home = Path(tmp)
            env = dict(HOME=tmp, PATH=f"{tmp}:/usr/bin:/bin")
            root = home / ".local/opt/webapps-shell"
            desktop = home / ".local/share/applications/webapps-shell.desktop"
            mime = home / ".local/share/mime/packages/webapps-shell.xml"
            link = home / ".local/bin/webapps-shell"
            script = home / "setup.run"
            template = Path(__file__).with_name("linux") / "installer.sh"
            arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(os.uname().machine, os.uname().machine)
            script.write_text(template.read_text().replace("@ARCH@", arch))
            with script.open("ab") as output, tarfile.open(mode="w:gz", fileobj=output) as archive:
                for name in ("webapps-shell", "icon.png"):
                    archive.addfile(tarfile.TarInfo(name))
            for name in ("xdg-mime", "update-mime-database", "update-desktop-database"):
                (home / name).symlink_to("/bin/true")
            move = home / "mv"
            move.write_text("""#!/bin/sh
case "$2" in
    */.webapps-update/new/webapps-shell) exit 77;;
    */.webapps-update/old/icon.png) if [ -f "$HOME/interrupt" ]; then exit 78; fi;;
esac
exec /bin/mv "$@"
""")
            move.chmod(0o700)

            def install(expect, *args):
                result = subprocess.run(["sh", script, "--yes", *args], env=env, capture_output=True, timeout=15)
                self.assertEqual(result.returncode, expect, result.stderr)
                self.assertEqual((root / ".webapps-update").exists(), expect == 78)

            install(2, "--dir")
            install(2, "--dir=")
            install(77)
            for path in (desktop, mime, link, root / ".webapps-install"):
                self.assertFalse(os.path.lexists(path), path)
            move.rename(home / "disabled")
            install(0)
            (home / "disabled").rename(move)
            desktop.write_text(desktop.read_text().replace("Name=@NAME@", "Name=Office"))
            original = mime.read_text()
            custom = original + "<!-- keep my changes -->\n"
            mime.write_text(custom)
            install(1)
            self.assertEqual(mime.read_text(), custom)
            mime.write_text(original)
            old = {p: p.read_bytes() for p in (desktop, mime, root / ".webapps-install")}
            install(77)
            self.assertEqual(old, {p: p.read_bytes() for p in old})
            self.assertEqual(os.readlink(link), str(root / "webapps-shell"))
            # Recovery itself may be interrupted. The following invocation
            # must restore the original tree before trying to update it.
            (home / "interrupt").touch()
            install(78)
            self.assertFalse((root / "webapps-shell").exists())
            move.rename(home / "disabled")
            install(0)
            self.assertIn("Name=Office", desktop.read_text())

            # An older updater could have saved a shared MIME file and
            # published its own before stopping. Recovery must keep the original.
            tx = root / ".webapps-update"
            (tx / "old").mkdir(parents=True)
            (tx / "new").mkdir()
            (tx / "publishing").touch()
            (tx / "path").write_text(f"{root}\n")
            (tx / "menu-paths").write_text(f"{desktop}\n{mime}\n{link}\n")
            for name in ("webapps-shell", "icon.png", "uninstall.sh"):
                shutil.copy2(root / name, tx / "old" / name)
            shutil.copy2(desktop, tx / "old/desktop")
            (tx / "old/mime").write_text(custom)
            (tx / "new/mime").write_text(original)
            install(1)
            self.assertEqual(mime.read_text(), custom)
            self.assertTrue((root / "webapps-shell").exists())
            mime.write_text(original)
            install(0, "--uninstall")
            for path in (root, desktop, mime, link):
                self.assertFalse(os.path.lexists(path), path)


if __name__ == "__main__":
    unittest.main()
