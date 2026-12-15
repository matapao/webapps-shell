"""Offline installer checks for the build job."""

from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, call, patch

import smoke
from stage import stage


class InstallerTests(unittest.TestCase):
    def test_identity(self):
        for extra in ('"id":"second"', '"ID":"second"', '"Id":"second"',
                      '"version":"2"', '"VERSION":"2"', '"graph":{"id":"node"}'):
            with self.subTest(extra=extra), TemporaryDirectory() as tmp, redirect_stdout(StringIO()):
                root = Path(tmp)
                app = root / "app"
                app.mkdir()
                (app / "index.html").write_text("<html></html>")
                (app / "app.json").write_text('{"id":"first","version":"1",' + extra + '}')
                if extra.startswith('"graph"'):
                    stage(app, root)
                    self.assertTrue((root / "apps" / "first" / "index.html").is_file())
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


if __name__ == "__main__":
    unittest.main()
