# Watches this desktop for terminal windows, also minimised ones and ones that close at once. Dot-source it, and
# call Start-Watch: it fails if the watch would miss the shortest one. Terminals open before that don't count.
Add-Type @'
using System; using System.Collections.Generic; using System.Diagnostics; using System.Runtime.InteropServices; using System.Text; using System.Threading;
public static class Terminals {
  delegate bool Each(IntPtr w, IntPtr p);
  [DllImport("user32.dll")] static extern bool EnumWindows(Each each, IntPtr p);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr w);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetWindowText(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
  static HashSet<IntPtr> open = new HashSet<IntPtr>();
  static readonly List<string> seen = new List<string>();
  static int count;
  static string About(IntPtr w) {
    var title = new StringBuilder(300); GetWindowText(w, title, 300);
    uint pid; GetWindowThreadProcessId(w, out pid);
    string name = "ended"; try { name = Process.GetProcessById((int)pid).ProcessName; } catch { }
    return DateTime.Now.ToString("HH:mm:ss.fff") + " '" + title + "' of " + name;
  }
  static void Look(bool first) {
    var now = new HashSet<IntPtr>();
    EnumWindows((w, p) => {
      var kind = new StringBuilder(64); GetClassName(w, kind, 64);
      string k = kind.ToString();
      if ((k == "ConsoleWindowClass" || k == "CASCADIA_HOSTING_WINDOW_CLASS") && IsWindowVisible(w)) {
        now.Add(w);
        if (!first && !open.Contains(w)) { string a = About(w); lock (seen) seen.Add(a); }
      }
      return true;
    }, IntPtr.Zero);
    open = now; count = now.Count;
  }
  public static int Open { get { return count; } }
  public static void Watch() {
    Look(true);
    var t = new Thread(() => { while (true) { Look(false); Thread.Sleep(3); } });
    t.IsBackground = true; t.Priority = ThreadPriority.Highest; t.Start();
  }
  public static string[] Take() { lock (seen) { var all = seen.ToArray(); seen.Clear(); return all; } }
}
'@

function Start-Watch {
    [Terminals]::Watch()
    foreach ($style in 'Normal', 'Minimized') {
        Start-Process cmd.exe '/c exit' -WindowStyle $style -Wait
        $until = (Get-Date).AddSeconds(5)
        do { Start-Sleep -Milliseconds 50; $seen = [Terminals]::Take() } while (-not $seen -and (Get-Date) -lt $until)
        if (-not $seen) { throw "the watch missed a terminal ($style) that was there" }
        "The watch saw the $style terminal opened to test it: $seen"
        Start-Sleep 1
        [void][Terminals]::Take()
    }
}
