# Watches this desktop for terminal windows, also minimised ones. Dot-source it, and call Start-Watch: it opens
# terminals to test the watch, and fails if the watch misses one that stays a second. One that ends at once can be
# gone before Windows has drawn it: it says how many of those it saw. Terminals open before that don't count.
Add-Type @'
using System; using System.Collections.Generic; using System.Diagnostics; using System.Runtime.InteropServices; using System.Text; using System.Threading;
public static class Terminals {
  delegate bool Each(IntPtr w, IntPtr p);
  [DllImport("user32.dll")] static extern bool EnumWindows(Each each, IntPtr p);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr w);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetWindowText(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
  [DllImport("winmm.dll")] static extern uint timeBeginPeriod(uint ms);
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
    timeBeginPeriod(1); // else a short sleep takes 16 ms
    Look(true);
    var t = new Thread(() => { while (true) { Look(false); Thread.Sleep(3); } });
    t.IsBackground = true; t.Priority = ThreadPriority.Highest; t.Start();
  }
  public static string[] Take() { lock (seen) { var all = seen.ToArray(); seen.Clear(); return all; } }
}
'@

function Open-Test($style, $arguments) {
    Start-Process cmd.exe $arguments -WindowStyle $style -Wait
    Start-Sleep -Milliseconds 500
    [Terminals]::Take()
}
function Start-Watch {
    [Terminals]::Watch()
    foreach ($style in 'Normal', 'Minimized') {
        $seen = Open-Test $style '/c ping -n 2 127.0.0.1'
        if (-not $seen) { throw "the watch missed a terminal ($style) that was there" }
        $short = @(1..5 | Where-Object { Open-Test $style '/c exit' }).Count
        "The watch saw the $style terminal opened to test it, and $short of 5 that ended at once: $seen"
    }
    Start-Sleep 1
    [void][Terminals]::Take()
}
