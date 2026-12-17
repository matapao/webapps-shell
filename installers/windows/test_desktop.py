"""Check both Windows setup declarations without running an installer."""

from pathlib import Path
import re
import unittest


def declarations(desktop):
    source = Path(__file__).with_name("webapps-shell.iss").read_text(encoding="utf-8")
    source = source.split("[Code]", 1)[0]
    source = re.sub(r"^#ifdef Desktop\n(.*?)^#else\n(.*?)^#endif$",
                    lambda m: m[1 if desktop else 2], source, flags=re.M | re.S)
    for name in ("Launcher", "OpenArg"):
        value, = re.findall(r'^ *#define ' + name + r' "(.*)"$', source, re.M)
        source = source.replace("{#" + name + "}", value)
    return source.splitlines()


class WindowsSetup(unittest.TestCase):
    def test_the_same_installation_opens_the_chosen_edition(self):
        for desktop, exe, verb in [(True, r"desktop\WebApps.exe", "--"), (False, "webapps-shell.exe", "open")]:
            with self.subTest(desktop=desktop):
                lines = declarations(desktop)
                self.assertIn("AppId=webapps-shell", lines)
                self.assertIn("UninstallLogMode=overwrite", lines)
                shortcut, = (s for s in lines if s.startswith("Name:"))
                finish, = (s for s in lines if s.startswith("Filename:"))
                for entry in (shortcut, finish):
                    self.assertIn(f'Filename: "{{app}}\\{exe}"', entry)
                    self.assertEqual("runminimized" in entry, not desktop)
                self.assertIn("AfterInstall: PinShortcut", shortcut)
                self.assertTrue(shortcut.startswith(r'Name: "{autoprograms}\{code:ShortcutName}"'))
                handlers = [s for s in lines if r"\shell\open\command" in s]
                self.assertEqual(len(handlers), 2)
                for entry in handlers:
                    self.assertTrue(entry.startswith("Root: HKCU;"))
                    self.assertIn(f'ValueData: """{{app}}\\{exe}"" {verb} ""%1"""', entry)
                    self.assertIn("Check: Register", entry)

    def test_desktop_is_staged_with_its_receipt_and_without_carried_apps(self):
        files = [s for s in declarations(True) if s.startswith("Source:")]
        self.assertFalse(any("carried-files" in s or r"\apps\*" in s for s in files))
        payload = [s for s in files if r"\desktop" in s]
        self.assertEqual(len(payload), 2)
        self.assertTrue(any("desktop-files" in s for s in payload))
        self.assertTrue(any(r"\desktop\*" in s for s in payload))
        for entry in payload:
            self.assertIn(r'DestDir: "{app}\.webapps-update\new', entry)
            self.assertIn("uninsneveruninstall", entry)
            self.assertNotIn("skipifsourcedoesntexist", entry)
        self.assertFalse(any(r"\desktop" in s for s in declarations(False) if s.startswith("Source:")))


if __name__ == "__main__":
    unittest.main()
