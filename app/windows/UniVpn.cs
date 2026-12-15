// Uni VPN for Windows: notification area icon plus the app window around the daemon's page.
// Role models: Cisco Secure Client and Mullvad VPN (left click on the icon opens the small
// fixed window, right click shows the menu, closing the window keeps the icon), Tailscale
// (menu with the state on top and Exit at the bottom), eduVPN and the icons of Windows itself
// (Windows Security, Bluetooth): the system's own menu, rounded on Windows 11, light or dark
// like the taskbar.
// Built by "uni-vpn setup" with the csc.exe of the .NET Framework (C# 5) against the WebView2 SDK.
// Arguments: --port N, --hidden (sign-in: icon only), --page P ("#settings", "&user=ab123"),
// --after PID (the copy this one replaces after an update, which quits first).

using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.Globalization;
using System.Drawing.Drawing2D;
using System.IO;
using System.IO.Pipes;
using System.Net;
using System.Security.AccessControl;
using System.Security.Principal;
using System.Text;
using System.Threading;
using System.Web.Script.Serialization;
using System.Windows.Forms;
using Microsoft.Web.WebView2.Core;
using Microsoft.Web.WebView2.WinForms;
using Microsoft.Win32;

static class Program
{
    // Taken at the start: an update moves the running file aside and puts the new one here.
    public static readonly string ExePath = Application.ExecutablePath;

    // The Microsoft Store's MSIX package (packaging/windows/msix): no scheduled task there, this
    // window starts the core itself, and the Store updates both.
    public static readonly bool Packaged = HasPackage();

    [System.Runtime.InteropServices.DllImport("kernel32.dll")]
    static extern int GetCurrentPackageFullName(ref int length, System.Text.StringBuilder name);

    static bool HasPackage()
    {
        try
        {
            int length = 0;
            return GetCurrentPackageFullName(ref length, null) == 122;  // ERROR_INSUFFICIENT_BUFFER
        }
        catch (Exception) { return false; }  // before Windows 8
    }

    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern bool SetProcessDPIAware();

    [System.Runtime.InteropServices.DllImport("kernel32.dll")]
    static extern bool GetNamedPipeServerSessionId(Microsoft.Win32.SafeHandles.SafePipeHandle pipe, out uint session);

    [System.Runtime.InteropServices.DllImport("kernel32.dll")]
    static extern bool GetNamedPipeServerProcessId(Microsoft.Win32.SafeHandles.SafePipeHandle pipe, out uint process);

    [System.Runtime.InteropServices.DllImport("kernel32.dll")]
    static extern IntPtr OpenProcess(uint access, bool inherit, uint process);

    [System.Runtime.InteropServices.DllImport("advapi32.dll")]
    static extern bool OpenProcessToken(IntPtr process, uint access, out IntPtr token);

    [System.Runtime.InteropServices.DllImport("kernel32.dll")]
    static extern bool CloseHandle(IntPtr handle);

    // Whether this account runs the process: a program of another account in this session
    // ("Run as different user") can open the pipe's name first.
    static bool OursProcess(uint process, SecurityIdentifier me)
    {
        IntPtr handle = OpenProcess(0x1000, false, process);  // PROCESS_QUERY_LIMITED_INFORMATION
        if (handle == IntPtr.Zero) return false;
        try
        {
            IntPtr token;
            if (!OpenProcessToken(handle, 0x0008, out token)) return false;  // TOKEN_QUERY
            try
            {
                using (WindowsIdentity owner = new WindowsIdentity(token)) return owner.User == me;
            }
            finally { CloseHandle(token); }
        }
        catch (Exception) { return false; }
        finally { CloseHandle(handle); }
    }

    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern bool AllowSetForegroundWindow(uint process);

    [STAThread]
    static void Main(string[] args)
    {
        // Sharp window and icon at 125 % and 150 % scaling instead of a stretched 96 dpi picture.
        try { SetProcessDPIAware(); } catch (Exception) { }
        int after;
        if (int.TryParse(Options.Value(args, "--after") ?? "", out after))
        {
            try { using (Process old = Process.GetProcessById(after)) old.WaitForExit(10000); }
            catch (Exception) { }
        }
        bool first;
        // Every account on the computer sees the same pipe names (fast user switching): this
        // one is this account's in this sign-in session.
        int session = Process.GetCurrentProcess().SessionId;
        string pipe;
        SecurityIdentifier user;
        using (WindowsIdentity me = WindowsIdentity.GetCurrent()) user = me.User;
        pipe = "uni-vpn-app-" + user.Value + "-" + session;
        using (Mutex mutex = new Mutex(true, "Local\\uni-vpn-app", out first))
        {
            if (!first)
            {
                // Already running: hand over what to show and quit, like a second click on the icon.
                string page = Options.Page(args);
                if (page == null) return;
                // This version's name, then an earlier version's: that one runs until it restarts after an update.
                foreach (string name in new string[] { pipe, "uni-vpn-app-" + Environment.UserName })
                {
                    try
                    {
                        using (NamedPipeClientStream client = new NamedPipeClientStream(".", name, PipeDirection.Out))
                        {
                            client.Connect(name == pipe ? 3000 : 1000);
                            // Another account can open a pipe of this name first: it must not get the
                            // page (an otpauth link carries the key). Its programs run in its own session
                            // or under its own account.
                            uint server, owner;
                            if (GetNamedPipeServerSessionId(client.SafePipeHandle, out server) && server == (uint)session &&
                                GetNamedPipeServerProcessId(client.SafePipeHandle, out owner) && OursProcess(owner, user))
                            {
                                // This copy was started by a click: it may hand the running one the
                                // right to bring its window to the front (else it opens behind the browser).
                                AllowSetForegroundWindow(owner);
                                byte[] data = Encoding.UTF8.GetBytes(page);
                                client.Write(data, 0, data.Length);
                            }
                            return;
                        }
                    }
                    catch (Exception) { }
                }
                return;
            }
            Application.EnableVisualStyles();
            Application.SetCompatibleTextRenderingDefault(false);
            Application.Run(new TrayApp(args, pipe));
        }
    }
}

static class Options
{
    public static string Value(string[] args, string name)
    {
        for (int i = 0; i + 1 < args.Length; i++)
        {
            if (args[i] == name) return args[i + 1];
        }
        return null;
    }

    // What to show: --page, or nothing at all with --hidden.
    public static string Page(string[] args)
    {
        // An otpauth:// link (the MFA portal's "follow this link"): the assistant reads its key.
        foreach (string arg in args)
            if (arg.StartsWith("otpauth:", StringComparison.OrdinalIgnoreCase)) return "#otpauth=" + Escape(arg);
        string page = Value(args, "--page");
        if (page != null) return page;
        return Array.IndexOf(args, "--hidden") >= 0 ? null : "";
    }

    // Percent-encodes everything but letters and digits (Uri.EscapeDataString keeps ' ( ) on
    // the .NET Framework's compatibility setting).
    static string Escape(string text)
    {
        StringBuilder result = new StringBuilder();
        foreach (byte b in Encoding.UTF8.GetBytes(text))
        {
            if ((b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')) result.Append((char)b);
            else result.Append('%').Append(b.ToString("X2"));
        }
        return result.ToString();
    }
}

class TrayApp : ApplicationContext
{
    readonly string baseUrl;
    readonly int port;
    readonly NotifyIcon icon = new NotifyIcon();
    readonly TrayMenu menu = new TrayMenu();
    // English until the service answers with the menu in the user's language (status.json?menu=).
    static readonly Dictionary<string, string> texts = new Dictionary<string, string> {
        {"look.connected", "Connected"}, {"look.connecting", "Connecting"}, {"look.disconnecting", "Disconnecting"},
        {"look.idle", "Not connected"}, {"look.offline", "No network"}, {"look.blocked", "Paused"},
        {"look.auth_failed", "Sign-in failed"}, {"look.keyring", "Action needed"}, {"look.error", "Error"},
        {"menu.not_running", "Not running"}, {"menu.connect", "Connect"}, {"menu.disconnect", "Disconnect"},
        {"menu.open", "Open Uni VPN"}, {"menu.settings", "Settings"}, {"menu.exit", "Exit"},
    };
    readonly System.Windows.Forms.Timer timer = new System.Windows.Forms.Timer();
    readonly SynchronizationContext ui;
    MainWindow window;
    string state = "unknown";
    bool busy;
    bool reachable;
    bool polling;
    int misses;
    DateTime lastStart = DateTime.MinValue;
    DateTime repairing = DateTime.MinValue;  // when the service last said that Repair runs
    string program = Stamp();
    string seen;
    bool restarting;
    // The window loads the status port's page only once status.json says the id in the
    // instance file (or without the file, as before): another account may run anything on the
    // port. The file is the service's (internal/daemon writeInstance), next to its log, and only
    // this account can read it.
    static readonly string instancePath = Path.Combine(
        Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "uni-vpn", "logs", "instance");
    Dictionary<string, object> instance = ReadInstance(null);
    bool allowed;

    public TrayApp(string[] args, string pipe)
    {
        if (!int.TryParse(Options.Value(args, "--port") ?? "", out port)) port = 1081;
        baseUrl = "http://127.0.0.1:" + port + "/";
        allowed = instance == null;
        // Not SynchronizationContext.Current: before a form exists it can be a plain context,
        // which runs Post on a thread pool thread, where the window's WebView2 cannot start
        // (RPC_E_CHANGED_MODE). This one posts to this thread.
        ui = new WindowsFormsSynchronizationContext();

        icon.MouseClick += delegate(object sender, MouseEventArgs e) { if (e.Button == MouseButtons.Left) Show(""); };
        icon.MouseUp += delegate(object sender, MouseEventArgs e) { if (e.Button == MouseButtons.Right) ShowMenu(); };
        icon.Visible = true;
        Render();

        timer.Interval = 3000;
        timer.Tick += delegate { Poll(); };
        timer.Start();
        Poll();

        Thread listener = new Thread(delegate() { Listen(pipe); });
        listener.IsBackground = true;
        listener.Start();

        string page = Options.Page(args);
        if (page != null) Show(page);
    }

    void Listen(string pipe)
    {
        while (true)
        {
            try
            {
                // Only this account may open it or make another instance of it (by default every
                // account may read).
                PipeSecurity security = new PipeSecurity();
                using (WindowsIdentity me = WindowsIdentity.GetCurrent())
                    security.AddAccessRule(new PipeAccessRule(me.User, PipeAccessRights.FullControl, AccessControlType.Allow));
                using (NamedPipeServerStream server = new NamedPipeServerStream(pipe, PipeDirection.In, 1,
                    PipeTransmissionMode.Byte, PipeOptions.None, 0, 0, security))
                {
                    server.WaitForConnection();
                    using (StreamReader reader = new StreamReader(server, Encoding.UTF8))
                    {
                        string page = reader.ReadToEnd();
                        ui.Post(delegate { Show(page); }, null);
                    }
                }
            }
            catch (Exception)
            {
                Thread.Sleep(1000);
            }
        }
    }

    public void Show(string page)
    {
        if (window == null || window.IsDisposed)
        {
            window = new MainWindow(baseUrl, page, delegate { Show(""); });
            // No WebView2 runtime: the window closed itself at once and the page is open in the browser.
            if (window.IsDisposed) return;
            window.Guard(allowed, allowed ? null : "");
        }
        if (window.IsDisposed) return;
        // The page that says another account holds the port, at once.
        instance = ReadInstance(instance);
        string held = Field(instance, "page");
        if (held != "") Guard(false, held);
        window.Open(page);
    }

    // null without the file (a version before it); a file that cannot be read just now keeps the last one.
    static Dictionary<string, object> ReadInstance(Dictionary<string, object> last)
    {
        if (!File.Exists(instancePath)) return null;
        try { return new JavaScriptSerializer().Deserialize<Dictionary<string, object>>(File.ReadAllText(instancePath, Encoding.UTF8)); }
        catch (Exception) { return last; }
    }

    static string Field(Dictionary<string, object> json, string key)
    {
        object value;
        return json != null && json.TryGetValue(key, out value) && value is string ? (string)value : "";
    }

    // Whether what answers on the port is this account's service (json: its status.json, or
    // null when nothing answered).
    void Check(Dictionary<string, object> json)
    {
        instance = ReadInstance(instance);
        if (instance == null) { Guard(true, null); return; }
        string id = Field(instance, "id"), held = Field(instance, "page");
        bool ours = json != null && id != "" && Field(json, "instance") == id;
        if (held != "") Guard(false, held);
        else if (ours) Guard(true, null);
        else if (json != null) Guard(false, "");  // not this account's service: nothing of it
        else Guard(false, null);  // nothing answers (a restart): the page stays, nothing loads
    }

    void Guard(bool allowed, string instead)
    {
        this.allowed = allowed;
        if (window != null && !window.IsDisposed) window.Guard(allowed, instead);
    }

    void ShowMenu()
    {
        Poll();
        string label = Label(state, reachable);
        bool canToggle = reachable && state != "disconnecting";
        int chosen = menu.Show(new TrayMenu.Item[] {
            new TrayMenu.Item(0, label, false),
            new TrayMenu.Item(1, T(On ? "menu.disconnect" : "menu.connect"), canToggle),
            null,
            new TrayMenu.Item(2, T("menu.open"), true),
            new TrayMenu.Item(3, T("menu.settings"), true),
            null,
            new TrayMenu.Item(4, T("menu.exit"), true),
        });
        if (chosen == 1) Toggle();
        else if (chosen == 2) Show("#main");
        else if (chosen == 3) Show("#settings");
        else if (chosen == 4) Exit();
    }

    void Exit()
    {
        icon.Visible = false;
        menu.Dispose();
        if (window != null) window.Quit();
        ExitThread();
    }

    WebClient Client()
    {
        WebClient client = new WebClient();
        client.Proxy = null;  // the system proxy is our own rule; loopback needs none
        client.Encoding = Encoding.UTF8;
        return client;
    }

    void Poll()
    {
        if (polling) return;
        polling = true;
        WebClient client = Client();
        client.DownloadStringCompleted += delegate(object sender, DownloadStringCompletedEventArgs e)
        {
            polling = false;
            Dictionary<string, object> json = null;
            if (e.Error == null && !e.Cancelled)
            {
                try { json = new JavaScriptSerializer().Deserialize<Dictionary<string, object>>(e.Result); }
                catch (Exception) { }
            }
            Check(json);
            // Else the menu says "Not running".
            reachable = json != null && allowed;
            if (reachable)
            {
                object value;
                state = json.TryGetValue("state", out value) ? Convert.ToString(value) : "unknown";
                busy = json.TryGetValue("busy", out value) && value is bool && (bool)value;
                if (json.TryGetValue("repairing", out value) && value is bool && (bool)value) repairing = DateTime.Now;
                if (json.TryGetValue("menu", out value) && value is Dictionary<string, object>)
                    foreach (KeyValuePair<string, object> entry in (Dictionary<string, object>)value)
                        texts[entry.Key] = Convert.ToString(entry.Value);
            }
            client.Dispose();
            Render();
            StartServiceIfDown();
            if (window != null && !window.IsDisposed) window.NoteDown(misses, reachable, T("menu.not_running"));
            RestartIfUpdated();
        };
        string languages = CultureInfo.CurrentUICulture.Name + "," + CultureInfo.InstalledUICulture.Name;
        // shell=1: this app restarts itself after updates (RestartIfUpdated).
        client.DownloadStringAsync(new Uri(baseUrl + "status.json?menu=" + Uri.EscapeDataString(languages) + "&shell=1"));
    }

    // Identifies the program file, which an update replaces.
    static string Stamp()
    {
        try
        {
            FileInfo file = new FileInfo(Program.ExePath);
            return file.Exists ? file.LastWriteTimeUtc.Ticks + "|" + file.Length : null;
        }
        catch (Exception) { return null; }
    }

    // After an update the new version takes over without a window, once this one's window is
    // closed (Chrome, Tailscale). The same file twice in a row: the update is complete.
    void RestartIfUpdated()
    {
        string now = Stamp();
        bool changed = now != null && now != program && now == seen;
        seen = now;
        if (!changed || restarting || (window != null && !window.IsDisposed && window.Visible)) return;
        restarting = true;
        try
        {
            ProcessStartInfo info = new ProcessStartInfo(Program.ExePath,
                "--port " + port + " --hidden --after " + Process.GetCurrentProcess().Id);
            info.UseShellExecute = false;
            Process.Start(info).Dispose();
        }
        catch (Exception)
        {
            // Stays as it is; tried again after the next update.
            program = now;
            restarting = false;
            return;
        }
        Exit();
    }

    // Nobody should need a terminal: a stopped service is started again from here. Not while
    // Repair restarts it: its setup ends the task and fails if it runs again before "/Run".
    void StartServiceIfDown()
    {
        misses = reachable ? 0 : misses + 1;
        if (misses < (Program.Packaged ? 1 : 2) || (DateTime.Now - lastStart).TotalSeconds < 60 || (DateTime.Now - repairing).TotalSeconds < 60) return;
        lastStart = DateTime.Now;
        if (Program.Packaged)
        {
            // Inside the package: the core next to this window's folder, with the package's identity.
            try
            {
                string core = Path.Combine(Path.GetDirectoryName(Path.GetDirectoryName(Program.ExePath)), "bin", "uni-vpn-core.exe");
                ProcessStartInfo own = new ProcessStartInfo(core, "daemon");
                own.CreateNoWindow = true;
                own.UseShellExecute = false;
                Process.Start(own).Dispose();
            }
            catch (Exception) { }
            return;
        }
        try
        {
            // This account's own task (task names hold for the whole computer), or the one of an
            // earlier version until the service has registered its own (service.AddAccountTask).
            string task = "uni-vpn-" + WindowsIdentity.GetCurrent().User.Value;
            ProcessStartInfo info = new ProcessStartInfo(Path.Combine(Environment.SystemDirectory, "cmd.exe"),
                "/d /c schtasks /Run /TN " + task + " || schtasks /Run /TN uni-vpn");
            info.CreateNoWindow = true;
            info.UseShellExecute = false;
            Process.Start(info).Dispose();
        }
        catch (Exception) { }
    }

    bool On { get { return state == "connected" || (busy && state != "disconnecting"); } }

    void Toggle()
    {
        WebClient client = Client();
        client.Headers.Add("X-Uni-VPN", "1");
        client.Headers.Add("Content-Type", "application/json");
        client.UploadStringCompleted += delegate { client.Dispose(); Poll(); };
        client.UploadStringAsync(new Uri(baseUrl + (On ? "api/disconnect" : "api/connect")), "POST", "{}");
    }

    static string T(string key)
    {
        string text;
        return texts.TryGetValue(key, out text) ? text : key;
    }

    static string Label(string state, bool reachable)
    {
        if (!reachable) return T("menu.not_running");
        string text;
        return texts.TryGetValue("look." + state, out text) ? text : state;
    }

    void Render()
    {
        string label = Label(state, reachable);
        icon.Text = "Uni VPN: " + label;
        Icon old = icon.Icon;
        icon.Icon = TrayIcon.Draw(state == "connected", reachable);
        if (old != null) TrayIcon.Destroy(old);
    }
}

// The system's own popup menu instead of a WinForms ContextMenuStrip: Windows draws it like
// the menus of its own notification area icons (rounded with Segoe UI Variable on Windows 11),
// light or dark like the taskbar, as the tray icon is.
class TrayMenu : NativeWindow, IDisposable
{
    public class Item
    {
        public readonly int Id;
        public readonly string Text;
        public readonly bool Enabled;
        public Item(int id, string text, bool enabled) { Id = id; Text = text; Enabled = enabled; }
    }

    const uint MF_STRING = 0x0, MF_GRAYED = 0x1, MF_SEPARATOR = 0x800;
    const uint TPM_RIGHTALIGN = 0x8, TPM_BOTTOMALIGN = 0x20, TPM_NONOTIFY = 0x80, TPM_RETURNCMD = 0x100, TPM_RIGHTBUTTON = 0x2;
    const int SM_MENUDROPALIGNMENT = 40;
    const int ForceDark = 2, ForceLight = 3;
    const int Offset = 100;  // TrackPopupMenuEx answers 0 for nothing chosen

    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern IntPtr CreatePopupMenu();
    [System.Runtime.InteropServices.DllImport("user32.dll", CharSet = System.Runtime.InteropServices.CharSet.Unicode)]
    static extern bool AppendMenu(IntPtr menu, uint flags, UIntPtr id, string text);
    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern int TrackPopupMenuEx(IntPtr menu, uint flags, int x, int y, IntPtr window, IntPtr rect);
    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern bool DestroyMenu(IntPtr menu);
    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern bool SetForegroundWindow(IntPtr window);
    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern bool PostMessage(IntPtr window, uint message, IntPtr wParam, IntPtr lParam);
    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern int GetSystemMetrics(int index);
    // Not in the SDK, but what Explorer, Notepad and the Windows Terminal use for dark menus:
    // SetPreferredAppMode and FlushMenuThemes, since Windows 10 1903 (build 18362).
    [System.Runtime.InteropServices.DllImport("uxtheme.dll", EntryPoint = "#135")]
    static extern int SetPreferredAppMode(int mode);
    [System.Runtime.InteropServices.DllImport("uxtheme.dll", EntryPoint = "#136")]
    static extern void FlushMenuThemes();

    public TrayMenu()
    {
        CreateHandle(new CreateParams());
    }

    // Windows' build number. Environment.OSVersion says 6.2.9200 on Windows 10 and 11 to a
    // program without a manifest that names them (this one).
    static int Build()
    {
        try
        {
            using (RegistryKey key = Registry.LocalMachine.OpenSubKey(@"SOFTWARE\Microsoft\Windows NT\CurrentVersion"))
            {
                int build;
                object value = key == null ? null : key.GetValue("CurrentBuildNumber");
                return value != null && int.TryParse(value.ToString(), out build) ? build : 0;
            }
        }
        catch (Exception) { return 0; }
    }

    static void FollowTaskbar()
    {
        if (Build() < 18362) return;  // the dark menus came with Windows 10 1903
        if (SystemInformation.HighContrast) return;  // a contrast theme draws its own colors
        try
        {
            SetPreferredAppMode(TrayIcon.LightTaskbar() ? ForceLight : ForceDark);
            FlushMenuThemes();
        }
        catch (Exception) { }
    }

    // The chosen item's id, or -1.
    public int Show(Item[] items)
    {
        FollowTaskbar();
        IntPtr menu = CreatePopupMenu();
        if (menu == IntPtr.Zero) return -1;
        try
        {
            foreach (Item item in items)
            {
                if (item == null) AppendMenu(menu, MF_SEPARATOR, UIntPtr.Zero, null);
                else AppendMenu(menu, MF_STRING | (item.Enabled ? 0 : MF_GRAYED), (UIntPtr)(uint)(item.Id + Offset), item.Text.Replace("&", "&&"));  // no access keys
            }
            // Without it the menu stays open after a click elsewhere (KB135788).
            SetForegroundWindow(Handle);
            Point at = Cursor.Position;
            uint flags = TPM_RETURNCMD | TPM_NONOTIFY | TPM_RIGHTBUTTON | TPM_BOTTOMALIGN;
            if (GetSystemMetrics(SM_MENUDROPALIGNMENT) != 0) flags |= TPM_RIGHTALIGN;
            int chosen = TrackPopupMenuEx(menu, flags, at.X, at.Y, Handle, IntPtr.Zero);
            PostMessage(Handle, 0, IntPtr.Zero, IntPtr.Zero);  // WM_NULL, same article
            return chosen >= Offset ? chosen - Offset : -1;
        }
        finally
        {
            DestroyMenu(menu);
        }
    }

    public void Dispose()
    {
        DestroyHandle();
    }
}

// A shield like the app icon: filled when connected, outlined otherwise, white on a dark
// taskbar and black on a light one, like the network and volume icons next to it.
static class TrayIcon
{
    [System.Runtime.InteropServices.DllImport("user32.dll")]
    static extern bool DestroyIcon(IntPtr handle);

    public static bool LightTaskbar()
    {
        using (RegistryKey key = Registry.CurrentUser.OpenSubKey(@"Software\Microsoft\Windows\CurrentVersion\Themes\Personalize"))
        {
            object value = key == null ? null : key.GetValue("SystemUsesLightTheme");
            return value is int && (int)value == 1;
        }
    }

    public static Icon Draw(bool filled, bool reachable)
    {
        int size = SystemInformation.SmallIconSize.Width;
        using (Bitmap bitmap = new Bitmap(size, size))
        using (Graphics g = Graphics.FromImage(bitmap))
        {
            g.SmoothingMode = SmoothingMode.AntiAlias;
            // A contrast theme sets the taskbar's colors whatever the light or dark mode says.
            Color color = SystemInformation.HighContrast ? SystemColors.WindowText : LightTaskbar() ? Color.Black : Color.White;
            if (!reachable) color = Color.FromArgb(128, color);
            float s = size / 16f;
            using (GraphicsPath path = new GraphicsPath())
            {
                path.AddLine(8 * s, 1.5f * s, 14 * s, 3.8f * s);
                path.AddLine(14 * s, 3.8f * s, 14 * s, 8 * s);
                path.AddBezier(14 * s, 8 * s, 14 * s, 11.5f * s, 11.5f * s, 13.6f * s, 8 * s, 15 * s);
                path.AddBezier(8 * s, 15 * s, 4.5f * s, 13.6f * s, 2 * s, 11.5f * s, 2 * s, 8 * s);
                path.AddLine(2 * s, 8 * s, 2 * s, 3.8f * s);
                path.CloseFigure();
                if (filled)
                {
                    using (Brush brush = new SolidBrush(color)) g.FillPath(brush, path);
                }
                else
                {
                    using (Pen pen = new Pen(color, 1.5f * s)) g.DrawPath(pen, path);
                }
            }
            return Icon.FromHandle(bitmap.GetHicon());
        }
    }

    public static void Destroy(Icon icon)
    {
        DestroyIcon(icon.Handle);
        icon.Dispose();
    }
}

class MainWindow : Form
{
    readonly string baseUrl;
    readonly WebView2 view = new WebView2();
    bool ready;
    bool loaded;
    bool quitting;
    string pending;
    string target;
    readonly Action reopen;
    DateTime reloaded = DateTime.MinValue;
    string failed;  // the page process that ended, until the page loaded again
    static DateTime browserEnded = DateTime.MinValue;
    // TrayApp.Check: whether the status port's page may load, and what the window has instead:
    // null (that page), "" (nothing), or the page that says another account holds the port.
    bool allowed = true;
    string shown;
    bool down;  // shown is the "Not running" note (NoteDown)
    // What the window shows while nothing answers, instead of a blank page or WebView2's error page.
    const string DownPage = "<!doctype html><meta charset=\"utf-8\"><meta name=\"color-scheme\" content=\"light dark\"><style>" +
        "body{margin:0;height:100vh;display:flex;align-items:center;justify-content:center;" +
        "background:#f4f5f7;color:#6e6e73;font:15px \"Segoe UI\",system-ui,sans-serif}" +
        "@media (prefers-color-scheme:dark){body{background:#141416;color:#9a9aa3}}</style><p>{}</p>";

    // reopen: a new window in this one's place (TrayApp.Show), when this one cannot show anything any more.
    public MainWindow(string baseUrl, string page, Action reopen)
    {
        this.baseUrl = baseUrl;
        this.reopen = reopen;
        pending = page;
        Text = "Uni VPN";
        Icon = Icon.ExtractAssociatedIcon(Application.ExecutablePath);
        AutoScaleMode = AutoScaleMode.None;
        float scale;
        using (Graphics g = Graphics.FromHwnd(IntPtr.Zero)) scale = g.DpiX / 96F;
        ClientSize = new Size((int)(420 * scale), (int)(660 * scale));
        FormBorderStyle = FormBorderStyle.FixedSingle;
        MaximizeBox = false;
        StartPosition = FormStartPosition.CenterScreen;
        // A short screen (1366x768 at 125 %): no taller than the work area of the screen it opens on
        // (CenterScreen takes the one with the mouse), and the page scrolls. Same pixels as ClientSize.
        Rectangle work = Screen.FromPoint(Cursor.Position).WorkingArea;
        if (Height > work.Height) ClientSize = new Size(ClientSize.Width, work.Height - (Height - ClientSize.Height));
        view.Dock = DockStyle.Fill;
        view.DefaultBackgroundColor = Color.Transparent;
        // Program Files is read only for the user: the browser profile goes next to the config.
        string data = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "uni-vpn", "WebView2");
        view.CreationProperties = new CoreWebView2CreationProperties();
        view.CreationProperties.UserDataFolder = data;
        // InPrivate: nothing of the page goes to disk, not the browsing history either, which
        // would keep an otpauth link's key (#otpauth=). The profile of earlier versions goes.
        view.CreationProperties.IsInPrivateModeEnabled = true;
        try { Directory.Delete(Path.Combine(data, "EBWebView", "Default"), true); }
        catch (Exception) { }
        Controls.Add(view);
        Init();
    }

    async void Init()
    {
        try
        {
            await view.EnsureCoreWebView2Async(null);
        }
        catch (Exception ex)
        {
            // No WebView2 runtime (Windows 10 without a current Edge): the page asked for in the
            // browser, but not an otpauth link's key (the browser's history would keep it). This
            // can happen before the constructor returns; Close then disposes the window.
            Note("WebView2 did not start (" + Thread.CurrentThread.GetApartmentState() + " thread): " + ex.GetType().FullName + " (0x" + ex.HResult.ToString("X8") + "): " + ex.Message);
            string page = pending ?? "";
            if (page.StartsWith("#otpauth=")) page = "";
            try { Process.Start(baseUrl + (page.StartsWith("&") ? "?" + page.Substring(1) : page)); }
            catch (Exception) { }
            quitting = true;
            Close();
            return;
        }
        CoreWebView2Settings settings = view.CoreWebView2.Settings;
        // On: Cut, Copy and Paste in text fields; the page blocks the menu everywhere else.
        settings.AreDefaultContextMenusEnabled = true;
        settings.AreDevToolsEnabled = false;
        settings.IsStatusBarEnabled = false;
        settings.IsZoomControlEnabled = false;
        settings.AreBrowserAcceleratorKeysEnabled = false;
        settings.IsPasswordAutosaveEnabled = false;
        settings.IsGeneralAutofillEnabled = false;
        settings.UserAgent = settings.UserAgent + " UniVPN";
        view.CoreWebView2.NavigationStarting += delegate(object sender, CoreWebView2NavigationStartingEventArgs e)
        {
            // Not this account's service, or not yet (the page reloads itself).
            if (!allowed && e.Uri.StartsWith(baseUrl)) { e.Cancel = true; return; }
            // Only web links: another scheme (a file, an app's own) would run without the browser's question.
            if (!Local(e.Uri)) { e.Cancel = true; if (e.Uri.StartsWith("http://") || e.Uri.StartsWith("https://")) Process.Start(e.Uri); }
        };
        view.CoreWebView2.NewWindowRequested += delegate(object sender, CoreWebView2NewWindowRequestedEventArgs e)
        {
            e.Handled = true;
            if (e.Uri.StartsWith("http://") || e.Uri.StartsWith("https://")) Process.Start(e.Uri);
        };
        // The service is still starting (sign-in) or restarting (update): try again shortly.
        // A link opened in the browser instead (NavigationStarting) leaves the page as it is.
        view.CoreWebView2.NavigationCompleted += delegate(object sender, CoreWebView2NavigationCompletedEventArgs e)
        {
            if (!e.IsSuccess && e.WebErrorStatus == CoreWebView2WebErrorStatus.OperationCanceled) return;
            // A page the service answered with an error (403: another account's service has the
            // port) reloads itself; retrying here as well would make it flicker.
            int status = 0;
            try { status = e.HttpStatusCode; } catch (Exception) { }  // older runtimes cannot say
            loaded = e.IsSuccess || status != 0;
            if (e.IsSuccess && status >= 200 && status < 300)
            {
                if (failed != null) { Note(failed + ", the page loaded again"); failed = null; }
                // The page has an otpauth link's key now: a page loaded again does not offer it once more.
                if (target != null && target.Contains("#otpauth=")) target = target.Substring(0, target.IndexOf('#'));
            }
            if (loaded || quitting) return;
            System.Windows.Forms.Timer retry = new System.Windows.Forms.Timer();
            retry.Interval = 2000;
            // Hidden, it stops; opening the window again loads the page (ShowPage, !loaded).
            retry.Tick += delegate { retry.Dispose(); if (Visible && !loaded && !quitting && shown == null) view.CoreWebView2.Navigate(target); };
            retry.Start();
        };
        // A process of the page ended (crash, out of memory, ended in Task Manager): WebView2
        // shows an error page instead, or without its browser process nothing at all.
        view.CoreWebView2.ProcessFailed += delegate(object sender, CoreWebView2ProcessFailedEventArgs e)
        {
            if (quitting) return;
            Note("A WebView2 process ended: " + e.ProcessFailedKind);
            if (e.ProcessFailedKind == CoreWebView2ProcessFailedKind.BrowserProcessExited)
            {
                // This WebView2 is closed for good: a new window takes this one's place, not
                // over and over when it ends at once again.
                // Counted only for a window that comes back: one that was hidden does not hold
                // back the next.
                bool open = Visible && (DateTime.Now - browserEnded).TotalSeconds >= 10;
                if (open) browserEnded = DateTime.Now;
                quitting = true;
                BeginInvoke((MethodInvoker)delegate { Close(); if (open) reopen(); });
            }
            else if (e.ProcessFailedKind == CoreWebView2ProcessFailedKind.RenderProcessExited)
            {
                loaded = false;  // opening the window again loads the page (ShowPage)
                // Not over and over for a page that ends it at once.
                if ((DateTime.Now - reloaded).TotalSeconds < 10) return;
                reloaded = DateTime.Now;
                failed = "A WebView2 process ended: " + e.ProcessFailedKind;
                view.CoreWebView2.Reload();
            }
        };
        ready = true;
        ShowPage(pending ?? "");
    }

    // Why the window did not open, for a bug report: the latest line only, next to the service's log.
    static void Note(string text)
    {
        try
        {
            string dir = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "uni-vpn", "logs");
            Directory.CreateDirectory(dir);
            File.WriteAllText(Path.Combine(dir, "app.log"), DateTime.Now.ToString("yyyy-MM-dd HH:mm:ss", CultureInfo.InvariantCulture) + " " + text + Environment.NewLine);
        }
        catch (Exception) { }
    }

    bool Local(string uri)
    {
        return uri.StartsWith(baseUrl) || uri.StartsWith("about:") || uri.StartsWith("data:");
    }

    // page: "" (as it is), "#main", "#settings", or "&user=ab123&university=ethz" from setup.
    void ShowPage(string page)
    {
        // Before WebView2 is ready: "as it is" keeps the page asked for (an otpauth link, Settings).
        if (!ready) { if (page != "") pending = page; return; }
        string current = view.Source == null ? "" : view.Source.ToString();
        if (shown == null && loaded && current.StartsWith(baseUrl) && (page == "" || page.StartsWith("#")))
        {
            if (page != "") view.CoreWebView2.ExecuteScriptAsync("location.hash = " + new JavaScriptSerializer().Serialize(page));
            return;
        }
        // A failed page loads again as the page it was (not "?app=1" alone).
        if ((loaded && shown == null) || target == null || page != "") target = baseUrl + "?app=1" + page;
        if (allowed) { shown = null; down = false; view.CoreWebView2.Navigate(target); }
        else if (!down) ShowInstead(shown ?? "");  // the page once this account's service answers (Guard)
    }

    public void Guard(bool allowed, string instead)
    {
        bool was = this.allowed;
        this.allowed = allowed;
        if (!ready) { if (instead != null) shown = instead; return; }
        // The note (NoteDown) stands for the blank page: replacing it every poll flickers.
        if (instead != null && instead != shown && !(instead == "" && down)) ShowInstead(instead);
        else if (allowed && !was && shown != null && Visible)
        {
            shown = null;
            down = false;
            view.CoreWebView2.Navigate(target ?? baseUrl + "?app=1");  // this account's again: the page asked for last
        }
    }

    // Nothing answers for two polls and the window has nothing (or a failed load): a short note
    // instead; the page as soon as it answers.
    public void NoteDown(int misses, bool reachable, string text)
    {
        if (!ready || quitting) return;
        if (down)
        {
            if (!reachable || !Visible) return;
            shown = null;
            down = false;
            view.CoreWebView2.Navigate(target ?? baseUrl + "?app=1");
        }
        else if (misses >= 2 && (shown == "" || (shown == null && !loaded)))
        {
            ShowInstead(DownPage.Replace("{}", WebUtility.HtmlEncode(text)));
            down = true;
        }
    }

    void ShowInstead(string instead)
    {
        shown = instead;
        down = false;
        if (instead == "") view.CoreWebView2.Navigate("about:blank");
        else view.CoreWebView2.NavigateToString(instead);
    }

    public void Open(string page)
    {
        ShowPage(page);
        if (!Visible) Show();
        if (WindowState == FormWindowState.Minimized) WindowState = FormWindowState.Normal;
        Activate();
        ShowView();
    }

    // WebView2 is not told when its window is hidden or minimized (CoreWebView2Controller.IsVisible):
    // the page would stay "visible" and keep checking sign-in codes. Its own Visible tells it.
    void ShowView()
    {
        if (view.Visible) return;
        view.Visible = true;
        view.Focus();  // hiding it took the keyboard focus from the page
    }

    protected override void OnResize(EventArgs e)
    {
        base.OnResize(e);
        if (!Visible) return;
        if (WindowState == FormWindowState.Minimized) view.Visible = false;
        else ShowView();
    }

    public void Quit()
    {
        quitting = true;
        Close();
    }

    // Closing keeps the notification area icon, like Cisco Secure Client.
    protected override void OnFormClosing(FormClosingEventArgs e)
    {
        if (!quitting && e.CloseReason == CloseReason.UserClosing)
        {
            e.Cancel = true;
            view.Visible = false;  // first: hidden with the window, the page would not be told
            Hide();
            return;
        }
        base.OnFormClosing(e);
    }
}
