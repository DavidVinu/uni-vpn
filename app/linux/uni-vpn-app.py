#!/usr/bin/env python3
"""Uni VPN for Linux: the app window around the daemon's page, plus a panel icon where the
desktop shows them (Ubuntu, KDE, most others; GNOME only with the AppIndicator extension).

Role models: GNOME apps (one window per app, a second start raises it), Tailscale and Cisco
Secure Client (panel icon with the state, Connect/Disconnect, Settings, Quit).
Runs with the distribution's Python, which has PyGObject; "uni-vpn setup" picks it.
Arguments: --port N, --hidden (sign-in: panel icon only), --page P ("#settings", "&user=ab123"),
--after PID (the copy this one replaces after an update, which quits first).
"""

import html
import json
import locale
import os
import shutil
import subprocess
import sys
import threading
import time
import urllib.parse
import urllib.request

import gi

# Blank windows with some graphics drivers (NVIDIA): the page draws without DMA-BUF just as well.
os.environ.setdefault("WEBKIT_DISABLE_DMABUF_RENDERER", "1")
gi.require_version("Gtk", "3.0")
for _version in ("4.1", "4.0"):
    try:
        gi.require_version("WebKit2", _version)
        break
    except ValueError:
        continue
from gi.repository import Gio, GLib, Gtk, WebKit2  # noqa: E402

try:
    gi.require_version("GdkX11", "3.0")
    from gi.repository import GdkX11  # noqa: E402
except (ValueError, ImportError):
    GdkX11 = None

try:
    gi.require_version("AyatanaAppIndicator3", "0.1")
    from gi.repository import AyatanaAppIndicator3 as AppIndicator  # noqa: E402
except (ValueError, ImportError):
    try:
        gi.require_version("AppIndicator3", "0.1")
        from gi.repository import AppIndicator3 as AppIndicator  # noqa: E402
    except (ValueError, ImportError):
        AppIndicator = None

APP_ID = "de.davidvinu.UniVPN"
# English until the service answers with the menu in the user's language (status.json?menu=).
TEXTS = {"look.connected": "Connected", "look.connecting": "Connecting", "look.disconnecting": "Disconnecting",
         "look.idle": "Not connected", "look.offline": "No network", "look.blocked": "Paused",
         "look.auth_failed": "Sign-in failed", "look.keyring": "Action needed", "look.error": "Error",
         "menu.not_running": "Not running", "menu.connect": "Connect", "menu.disconnect": "Disconnect",
         "menu.open": "Open Uni VPN", "menu.settings": "Settings", "menu.quit_short": "Quit"}
# What the window shows while nothing answers, instead of a blank page (show_down).
DOWN_PAGE = ('<!doctype html><meta charset="utf-8"><meta name="color-scheme" content="light dark"><style>'
             'body{margin:0;height:100vh;display:flex;align-items:center;justify-content:center;'
             'background:#f4f5f7;color:#6e6e73;font:15px system-ui,sans-serif}'
             '@media (prefers-color-scheme:dark){body{background:#141416;color:#9a9aa3}}</style><p>{}</p>')
SCRIPT = os.path.abspath(__file__)
# The loopback API needs no proxy, and the system proxy is uni-vpn's own rule.
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def desktop_query():
    """The desktop session this app runs in, for the service, which may not know it: Chrome on
    Xfce and LXQt reads the proxy rule only when it starts (internal/sysproxy ChromeReadsSettings)."""
    names = ("XDG_CURRENT_DESKTOP", "DESKTOP_SESSION", "GNOME_DESKTOP_SESSION_ID", "KDE_FULL_SESSION")
    return "".join("&" + name + "=" + urllib.parse.quote(os.environ[name], safe="")
                   for name in names if os.environ.get(name))


def system_languages():
    """The desktop's languages, most wanted first: LANGUAGE="de:en", else LC_ALL, LC_MESSAGES, LANG."""
    for name in ("LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"):
        value = os.environ.get(name, "")
        if value and value not in ("C", "POSIX"):
            return ",".join(part.split(".")[0] for part in value.split(":"))
    return locale.getlocale()[0] or "en"


def instance_path():
    """The service's instance file (internal/daemon writeInstance), next to its log."""
    state = os.environ.get("XDG_STATE_HOME") or os.path.join(os.path.expanduser("~"), ".local", "state")
    return os.path.join(state, "uni-vpn", "instance")


def read_instance(last):
    """The instance file, which only this account can read: None without it (a version before
    it), else its id and the page that says another account holds the port. A file that cannot
    be read just now keeps the last one."""
    try:
        with open(instance_path(), encoding="utf-8") as file:
            data = json.load(file)
    except FileNotFoundError:
        return None
    except (OSError, ValueError):
        return last
    if not isinstance(data, dict):
        return last
    return {"id": str(data.get("id") or ""), "page": str(data.get("page") or "")}


def option(args, name):
    return args[args.index(name) + 1] if name in args[:-1] else None


def stamp():
    """Identifies this program's file, which an update replaces."""
    try:
        st = os.stat(SCRIPT)
    except OSError:
        return None
    return st.st_ino, st.st_size, st.st_mtime_ns


def wait_for(pid, seconds=10.0):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        try:
            os.kill(pid, 0)
        except OSError:
            return
        time.sleep(0.1)


def page_from(args):
    """What to show: --page, nothing with --hidden, otherwise the window as it is."""
    # An otpauth:// link (the MFA portal's "follow this link"): the assistant reads its key.
    for arg in args:
        if arg.lower().startswith("otpauth:"):
            return "#otpauth=" + urllib.parse.quote(arg, safe="")
    page = option(args, "--page")
    if page is not None:
        return page
    return None if "--hidden" in args else ""


def window_height(display):
    """660, or less on a short screen: the window cannot be resized, so the page scrolls in it."""
    try:
        if display.__gtype__.name.startswith("GdkWayland"):
            # Wayland tells an app neither where the pointer is nor where its window opens:
            # the window may open on any monitor, so it fits the shortest.
            monitors = [display.get_monitor(i) for i in range(display.get_n_monitors())]
        else:
            # The monitor GTK centres the window on: the pointer's.
            _screen, x, y = display.get_default_seat().get_pointer().get_position()
            monitors = [display.get_monitor_at_point(x, y)]
        heights = []
        for monitor in monitors:
            area, full = monitor.get_workarea(), monitor.get_geometry()
            # Room for the title bar; Wayland gives the whole screen as work area, so also for a panel.
            heights.append(area.height - (50 if area.height < full.height else 90))
    except (AttributeError, TypeError, ValueError):
        return 660
    return max(300, min([660] + heights))


class App(Gtk.Application):
    def __init__(self):
        super().__init__(application_id=APP_ID, flags=Gio.ApplicationFlags.HANDLES_COMMAND_LINE)
        self.base = "http://127.0.0.1:1081/"
        self.port = "1081"
        self.window = None
        self.view = None
        self.target = None  # the page asked for last, which a failed or ended page loads again
        self.reloaded = float("-inf")
        self.indicator = None
        self.status = {}
        self.reachable = False
        self.items = {}
        self.started = False
        self.misses = 0
        self.last_start = float("-inf")  # time.monotonic() counts from boot: no wait right after it
        self.repairing = float("-inf")  # when the service last said that Repair runs
        self.program = stamp()
        self.seen = None
        self.restarting = False
        # The window loads the status port's page only once status.json says the id in the
        # instance file (or without the file, as before): another account may run anything on
        # the port. shown is what the window has instead: None (that page), "" (nothing), or
        # the page that says another account holds the port.
        self.instance = read_instance(None)
        self.allowed = self.instance is None
        self.shown = None
        self.down = False  # shown is the "Not running" note (show_down)
        self.failed = False  # the page's last load failed (nothing answered)

    # A second start (app grid, "uni-vpn app") reaches the running instance here.
    def do_command_line(self, command_line):
        args = command_line.get_arguments()[1:]
        if not self.started:
            self.started = True
            port = option(args, "--port")
            if port and port.isdigit():
                self.base = f"http://127.0.0.1:{int(port)}/"
                self.port = str(int(port))
            quit_action = Gio.SimpleAction.new("quit", None)
            quit_action.connect("activate", lambda *_args: self.quit())
            self.add_action(quit_action)
            self.set_accels_for_action("app.quit", ["<Control>q"])
            if AppIndicator:
                self.start_indicator()
            self.poll()
            GLib.timeout_add_seconds(3, self.poll)
        page = page_from(args)
        if page is not None:
            self.show(page)
        return 0

    def start_indicator(self):
        self.hold()  # keeps running with the window closed
        indicator = AppIndicator.Indicator.new(APP_ID, "network-vpn-disconnected-symbolic",
                                               AppIndicator.IndicatorCategory.APPLICATION_STATUS)
        indicator.set_title("Uni VPN")
        menu = Gtk.Menu()
        self.items["state"] = Gtk.MenuItem(label="")
        self.items["state"].set_sensitive(False)
        self.items["toggle"] = Gtk.MenuItem(label=TEXTS["menu.connect"])
        self.items["toggle"].connect("activate", lambda _item: self.toggle())
        entries = [self.items["state"], self.items["toggle"], Gtk.SeparatorMenuItem()]
        for key, page in (("menu.open", "#main"), ("menu.settings", "#settings")):
            entry = self.items[key] = Gtk.MenuItem(label=TEXTS[key])
            entry.connect("activate", lambda _item, p=page: self.show(p))
            entries.append(entry)
        entries.append(Gtk.SeparatorMenuItem())
        quit_item = self.items["menu.quit_short"] = Gtk.MenuItem(label=TEXTS["menu.quit_short"])
        quit_item.connect("activate", lambda _item: self.quit())
        entries.append(quit_item)
        for entry in entries:
            menu.append(entry)
        menu.show_all()
        indicator.set_menu(menu)
        indicator.set_secondary_activate_target(self.items["toggle"])
        indicator.set_status(AppIndicator.IndicatorStatus.ACTIVE)
        self.indicator = indicator

    def on(self):
        state = self.status.get("state")
        return state == "connected" or (bool(self.status.get("busy")) and state != "disconnecting")

    def poll(self):
        def fetch():
            try:
                # shell=1: this app restarts itself after updates (restart_if_updated).
                url = (self.base + "status.json?menu=" + urllib.parse.quote(system_languages()) + "&shell=1" +
                       desktop_query())
                with OPENER.open(url, timeout=3) as response:
                    data = json.loads(response.read().decode("utf-8"))
                if not isinstance(data, dict):
                    data = None
            except (OSError, ValueError):
                data = None
            GLib.idle_add(self.render, data)

        threading.Thread(target=fetch, daemon=True).start()
        return True

    def start_service_if_down(self):
        """Nobody should need a terminal: a stopped service is started again from here. Not while
        Repair restarts it (as on Windows and macOS, where that would make it fail)."""
        self.misses = 0 if self.reachable else self.misses + 1
        now = time.monotonic()
        if self.misses < 2 or now - self.last_start < 60 or now - self.repairing < 60:
            return
        self.last_start = time.monotonic()
        try:
            subprocess.Popen(["systemctl", "--user", "start", "uni-vpn.service"], stdin=subprocess.DEVNULL,
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        except OSError:
            pass

    def restart_if_updated(self):
        """After an update the new version takes over without a window, once this one's window is
        closed (Chrome, Tailscale). The same file twice in a row: the update is complete."""
        now = stamp()
        changed = now is not None and now != self.program and now == self.seen
        self.seen = now
        if not changed or self.restarting or (self.window and self.window.get_visible()):
            return
        self.restarting = True
        try:
            # In this process's place: a copy started next to it would go with it when it runs as
            # a systemd service of its own (the Repair button starts it so), which ends with its
            # first process. The bus connection closes on exec, which frees the app's name.
            os.execv(sys.executable, [sys.executable, SCRIPT, "--port", self.port, "--hidden"])
        except OSError:
            self.program, self.restarting = now, False  # stays as it is; tried again after the next update

    def render(self, data):
        self.check(data)
        if not self.allowed:
            data = None  # the menu says "Not running"
        self.reachable = data is not None
        if data and data.get("repairing") is True:
            self.repairing = time.monotonic()
        self.start_service_if_down()
        self.restart_if_updated()
        self.status = data or {}
        TEXTS.update(self.status.get("menu") or {})
        self.note_down()
        state = self.status.get("state", "")
        label = TEXTS.get("look." + state, state) if self.reachable else TEXTS["menu.not_running"]
        if self.indicator:
            connected = state == "connected"
            self.indicator.set_icon_full("network-vpn-symbolic" if connected else "network-vpn-disconnected-symbolic",
                                         "Uni VPN: " + label)
            self.items["state"].set_label(label)
            self.items["toggle"].set_label(TEXTS["menu.disconnect" if self.on() else "menu.connect"])
            for key in ("menu.open", "menu.settings", "menu.quit_short"):
                self.items[key].set_label(TEXTS[key])
            self.items["toggle"].set_sensitive(self.reachable and state != "disconnecting")
        return False

    def toggle(self):
        path = "api/disconnect" if self.on() else "api/connect"
        request = urllib.request.Request(self.base + path, data=b"{}", method="POST",
                                         headers={"X-Uni-VPN": "1", "Content-Type": "application/json"})

        def send():
            try:
                OPENER.open(request, timeout=20).close()
            except OSError:
                pass
            GLib.idle_add(self.poll_once)

        threading.Thread(target=send, daemon=True).start()

    def poll_once(self):
        self.poll()
        return False  # poll returns True for its 3 s timer: an idle callback would run forever

    def check(self, data):
        """Whether what answers on the port is this account's uni-vpn (data: its status.json, or
        None when nothing answered)."""
        self.instance = read_instance(self.instance)
        if self.instance is None:
            self.guard(True, None)
            return
        ours = data is not None and self.instance["id"] != "" and data.get("instance") == self.instance["id"]
        if self.instance["page"]:
            self.guard(False, self.instance["page"])
        elif ours:
            self.guard(True, None)
        elif data is not None:
            self.guard(False, "")  # not this account's uni-vpn: nothing of it
        else:
            self.guard(False, None)  # nothing answers (a restart): the page stays, nothing loads

    def note_down(self):
        """Nothing answers for two polls and the window has nothing (or a failed load): a short
        note instead of a blank window; the page as soon as it answers."""
        if self.view is None:
            return
        if self.down and self.reachable:
            if self.window.get_visible():
                self.shown, self.down = None, False
                self.view.load_uri(self.target)
        elif not self.down and self.misses >= 2 and (self.shown == "" or (self.shown is None and self.failed)):
            self.show_down()

    def show_down(self):
        self.show_instead(DOWN_PAGE.replace("{}", html.escape(TEXTS["menu.not_running"])))
        self.down = True

    def guard(self, allowed, instead):
        was, self.allowed = self.allowed, allowed
        if self.view is None:
            return
        if instead is not None and instead != self.shown and not (instead == "" and self.down):
            # The note (note_down) stands for the blank page: replacing it every poll flickers.
            self.show_instead(instead)
        elif allowed and not was and self.shown is not None and self.window.get_visible():
            self.shown, self.down = None, False
            self.view.load_uri(self.target)  # this account's again: the page asked for last

    def show_instead(self, instead):
        self.shown, self.down = instead, False
        if instead:
            self.view.load_html(instead, "about:blank")
        else:
            self.view.load_uri("about:blank")

    # --- window --------------------------------------------------------------

    def show(self, page):
        if self.window is None:
            self.window = Gtk.ApplicationWindow(application=self, title="Uni VPN")
            self.window.set_default_size(420, window_height(self.window.get_display()))
            self.window.set_resizable(False)
            self.window.set_position(Gtk.WindowPosition.CENTER)
            self.window.set_icon_name(APP_ID)
            # Nothing of the page on disk: WebKit's cache kept an otpauth link's key (#otpauth=),
            # also after uninstall. The page stores nothing. What earlier versions kept goes.
            for base in (GLib.get_user_cache_dir(), GLib.get_user_data_dir()):
                shutil.rmtree(os.path.join(base, APP_ID), ignore_errors=True)
            self.view = WebKit2.WebView(is_ephemeral=True)
            settings = self.view.get_settings()
            settings.set_enable_developer_extras(False)
            settings.set_user_agent_with_application_details("UniVPN", "")
            self.view.connect("decide-policy", self.on_policy)
            self.view.connect("context-menu", self.on_context_menu)
            self.view.connect("load-failed", self.on_failed)
            self.view.connect("web-process-terminated", self.on_terminated)
            self.view.connect("load-changed", self.on_load_changed)
            self.window.add(self.view)
            self.window.connect("delete-event", self.on_close)
            # Ctrl+W closes the window as its X does, Ctrl+Q quits like the panel menu's Quit (Cmd+W
            # and Cmd+Q on the Mac).
            close = Gio.SimpleAction.new("close", None)
            close.connect("activate", lambda *_args: self.window and self.window.close())
            self.window.add_action(close)
            self.set_accels_for_action("win.close", ["<Control>w"])
        self.instance = read_instance(self.instance)
        if self.instance is not None and self.instance["page"]:
            self.allowed = False
            self.show_instead(self.instance["page"])
        self.load(page)
        self.window.show_all()
        # The panel menu's click reaches no GTK event: without a time of its own the window
        # would open behind the one the user worked in last (focus-stealing prevention).
        gdk_window = self.window.get_window()
        if GdkX11 and isinstance(gdk_window, GdkX11.X11Window):
            self.window.present_with_time(GdkX11.x11_get_server_time(gdk_window))
        else:
            self.window.present()

    def load(self, page):
        """page: "" (as it is), "#main", "#settings", or "&user=ab123&university=ethz" from setup."""
        current = self.view.get_uri() or ""
        if self.shown is None and current.startswith(self.base) and (page == "" or page.startswith("#")):
            if page:
                self.view.run_javascript(f"location.hash = {json.dumps(page)}", None, None, None)
            return
        # Nothing shown (a load that failed, a page process that ended): "as it is" is the page
        # asked for last (Settings, setup's prefill), not the main page.
        if page or self.target is None:
            self.target = self.base + "?app=1" + page
        if self.allowed:
            self.shown, self.down = None, False
            self.view.load_uri(self.target)
        elif self.misses >= 2 and self.shown in (None, ""):
            self.show_down()  # until this account's uni-vpn answers (check)
        elif self.shown is None:
            self.show_instead("")  # until this account's uni-vpn answers (check)

    def on_policy(self, _view, decision, kind):
        if kind in (WebKit2.PolicyDecisionType.NAVIGATION_ACTION, WebKit2.PolicyDecisionType.NEW_WINDOW_ACTION):
            uri = decision.get_navigation_action().get_request().get_uri()
            if uri.startswith(self.base) and not self.allowed:
                decision.ignore()  # not this account's uni-vpn, or not yet (the page reloads itself)
                return True
            if not uri.startswith(self.base) and not uri.startswith("about:"):
                # Links to anything but the page itself (MFA portal) go to the default browser;
                # only web links: another scheme would run without the browser's question.
                if uri.startswith(("http://", "https://")):
                    try:
                        Gio.AppInfo.launch_default_for_uri(uri, None)
                    except GLib.Error:
                        pass  # no browser for web links: the page stays (never the link in here)
                decision.ignore()
                return True
        return False

    def on_context_menu(self, _view, menu, *rest):
        """No browser menu, except Cut/Copy/Paste in text fields and Copy for text selected in the
        log (the page blocks the menu everywhere else)."""
        hit = rest[-1]
        if hit.context_is_editable():
            return False
        if not hit.context_is_selection():
            return True
        for item in menu.get_items():  # not "Copy Link with Highlight", a link into this window
            if item.get_stock_action() != WebKit2.ContextMenuAction.COPY:
                menu.remove(item)
        return menu.get_n_items() == 0

    def on_failed(self, view, _event, _uri, error):
        if error.matches(WebKit2.NetworkError.quark(), WebKit2.NetworkError.CANCELLED):
            return False  # a link that went to the browser instead
        # The service is still starting (sign-in) or restarting (update): try again shortly.
        self.failed = True

        def retry():
            if self.view is view and self.window.get_visible() and self.shown is None:
                view.load_uri(self.target)  # the page asked for (Settings), not the main one
            return False

        GLib.timeout_add_seconds(2, retry)
        return True

    def on_load_changed(self, _view, event):
        if event == WebKit2.LoadEvent.COMMITTED and (self.view.get_uri() or "").startswith(self.base):
            self.failed = False
        # The page has an otpauth link's key now: a page loaded again (ended process, retry) does
        # not offer it once more.
        if (event == WebKit2.LoadEvent.COMMITTED and self.target and "#otpauth=" in self.target
                and (self.view.get_uri() or "").startswith(self.base)):
            self.target = self.target.split("#", 1)[0]

    def on_terminated(self, view, reason):
        # The page's process ended (crash, out of memory): the window stays blank until the page
        # loads again. Not over and over for a page that ends it at once; a click on the app or
        # the panel menu loads it then (load).
        if reason == WebKit2.WebProcessTerminationReason.TERMINATED_BY_API or time.monotonic() - self.reloaded < 10:
            return
        self.reloaded = time.monotonic()
        if self.allowed and self.shown is None:
            view.load_uri(self.target)
        elif self.down:
            self.show_down()
        else:
            self.show_instead(self.shown or "")  # the page once this account's uni-vpn answers

    def on_close(self, window, _event):
        if self.indicator:
            window.hide()  # the panel icon stays, like Cisco Secure Client
            return True
        self.window = self.view = None
        return False


def main():
    after = option(sys.argv, "--after")
    if after and after.isdigit():
        wait_for(int(after))
    GLib.set_prgname(APP_ID)
    GLib.set_application_name("Uni VPN")
    return App().run(sys.argv)


if __name__ == "__main__":
    sys.exit(main())
