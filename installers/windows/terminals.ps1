# Watches this desktop for terminal windows, also minimised ones. Dot-source it, and call Start-Watch: it opens
# terminals to test the watch, and fails if the watch misses one that stays a second. One that ends at once can be
# gone before Windows has drawn it: it says how many of those it saw. Terminals open before that don't count,
# nor do those the computer itself opens: started by Windows' own programs, with nothing of WebApps or the test between.
Add-Type -IgnoreWarnings @'
using System; using System.Collections.Generic; using System.Runtime.InteropServices; using System.Text; using System.Threading;
public static class Terminals {
  delegate bool Each(IntPtr w, IntPtr p);
  [DllImport("user32.dll")] static extern bool EnumWindows(Each each, IntPtr p);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr w);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetWindowText(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
  [DllImport("winmm.dll")] static extern uint timeBeginPeriod(uint ms);
  static HashSet<IntPtr> open = new HashSet<IntPtr>();
  static readonly List<string> seen = new List<string>(), others = new List<string>();
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)] struct Entry {
    public uint size, usage, pid; public IntPtr heap; public uint module, threads, parent; public int priority; public uint flags;
    [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 260)] public string name;
  }
  [DllImport("kernel32.dll")] static extern IntPtr CreateToolhelp32Snapshot(uint what, uint pid);
  [DllImport("kernel32.dll", CharSet = CharSet.Unicode)] static extern bool Process32FirstW(IntPtr h, ref Entry e);
  [DllImport("kernel32.dll", CharSet = CharSet.Unicode)] static extern bool Process32NextW(IntPtr h, ref Entry e);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
  // The program and those that started it, the nearest first, as far back as they still run.
  static List<string> Line(uint pid) {
    var all = new Dictionary<uint, Entry>(); var line = new List<string>();
    IntPtr h = CreateToolhelp32Snapshot(2, 0);
    var e = new Entry(); e.size = (uint)Marshal.SizeOf(typeof(Entry));
    for (bool more = Process32FirstW(h, ref e); more; more = Process32NextW(h, ref e)) all[e.pid] = e;
    CloseHandle(h);
    while (line.Count < 20 && pid != 0 && all.TryGetValue(pid, out e)) { line.Add(e.name.ToLowerInvariant()); pid = e.parent; }
    return line;
  }
  static readonly string[] hosts = { "conhost.exe", "openconsole.exe", "windowsterminal.exe" };
  static readonly string[] ours = { "webapps.exe", "webapps-shell.exe", "claude.exe", "codex.exe", "node.exe", "msedge.exe", "chrome.exe", "powershell.exe", "pwsh.exe" };
  // Windows Terminal says nothing of whose window it shows, and a line that breaks off could be anyone's: both count.
  static bool Theirs(List<string> line) {
    return line.Count > 1 && Array.IndexOf(hosts, line[0]) < 0 && !line.Exists(n => Array.IndexOf(ours, n) >= 0) &&
      (line.Contains("services.exe") || line.Contains("explorer.exe") || line.Contains("wininit.exe"));
  }
  static int count;
  static void Saw(IntPtr w) {
    uint pid; GetWindowThreadProcessId(w, out pid);
    var line = Line(pid);
    var title = new StringBuilder(300); GetWindowText(w, title, 300);
    string about = DateTime.Now.ToString("HH:mm:ss.fff") + " '" + title + "' of " + (line.Count == 0 ? "one that ended" : string.Join(" < ", line));
    lock (seen) (Theirs(line) ? others : seen).Add(about);
  }
  static void Look(bool first) {
    var now = new HashSet<IntPtr>();
    EnumWindows((w, p) => {
      var kind = new StringBuilder(64); GetClassName(w, kind, 64);
      string k = kind.ToString();
      if ((k == "ConsoleWindowClass" || k == "CASCADIA_HOSTING_WINDOW_CLASS") && IsWindowVisible(w)) {
        now.Add(w);
        if (!first && !open.Contains(w)) Saw(w);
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
  static string[] Empty(List<string> list) { lock (seen) { var all = list.ToArray(); list.Clear(); return all; } }
  public static string[] Take() { return Empty(seen); }
  public static string[] Others() { return Empty(others); }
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
