// Uni VPN for macOS: menu bar item plus the app window around the daemon's page.
// Role models: Tailscale (menu bar item that shows the state, Dock icon only while the
// window is open), Cisco Secure Client (small fixed window), macOS System Settings (Cmd+,).
// Built by "uni-vpn setup" with swiftc; the port comes from Info.plist (UniVPNPort).

import Cocoa
import ServiceManagement
import UniformTypeIdentifiers
import WebKit

let port = (Bundle.main.object(forInfoDictionaryKey: "UniVPNPort") as? String).flatMap { Int($0) } ?? 1081
let base = URL(string: "http://127.0.0.1:\(port)/")!
let windowSize = NSSize(width: 420, height: 660)
let showNote = Notification.Name("de.davidvinu.uni-vpn.app.show")
// Where the automatic updates put the new app (internal/desktop): /Applications belongs to root.
let updatedApp = NSHomeDirectory() + "/Library/Application Support/uni-vpn/app/desktop/Uni VPN.app"

func argument(_ name: String) -> String? {
    let args = CommandLine.arguments
    guard let i = args.firstIndex(of: name), i + 1 < args.count else { return nil }
    return args[i + 1]
}

func resolved(_ path: String) -> String { URL(fileURLWithPath: path).resolvingSymlinksInPath().standardizedFileURL.path }

// The app that should run: the updated one once there is one.
func currentApp() -> String {
    resolved(FileManager.default.fileExists(atPath: updatedApp + "/Contents/MacOS/Uni VPN") ? updatedApp : Bundle.main.bundlePath)
}

// Identifies the program file of app, which an update replaces.
func stamp(_ app: String) -> String? {
    guard let a = try? FileManager.default.attributesOfItem(atPath: app + "/Contents/MacOS/Uni VPN") else { return nil }
    return "\(a[.systemFileNumber] ?? "")|\(a[.size] ?? "")|\((a[.modificationDate] as? Date)?.timeIntervalSince1970 ?? 0)"
}

struct Status {
    var state = "unknown"
    var busy = false
    var reachable = false
    var repairing = false
    var instance = ""
    var messageId = ""
    var menu: [String: String] = [:]
    var on: Bool { state == "connected" || (busy && state != "disconnecting") }
}

// The service's instance file (internal/daemon writeInstance), next to its log, which only this
// account can read: its id, and the page that says another account holds the port.
let instancePath = NSHomeDirectory() + "/Library/Logs/uni-vpn/instance"

// This account's service (setup writes it) and its copy of the core.
let agentPlist = NSHomeDirectory() + "/Library/LaunchAgents/de.davidvinu.uni-vpn.plist"
let corePath = NSHomeDirectory() + "/Library/Application Support/uni-vpn/app/bin/uni-vpn-core"

// Until uni-vpn is set up for this account, what answers on the port is not its uni-vpn (another
// account's, with fast user switching), with or without the instance file.
func isSetUp() -> Bool {
    FileManager.default.fileExists(atPath: agentPlist) && FileManager.default.isExecutableFile(atPath: corePath)
}

struct Instance {
    var id: String
    var page: String
}

// nil without the file (a version before it); a file that cannot be read just now keeps the last one.
func readInstance(_ last: Instance?) -> Instance? {
    guard FileManager.default.fileExists(atPath: instancePath) else { return nil }
    guard let data = FileManager.default.contents(atPath: instancePath),
          let json = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else { return last }
    return Instance(id: json["id"] as? String ?? "", page: json["page"] as? String ?? "")
}

// English until the service answers with the menus in the user's language (status.json?menu=).
var texts: [String: String] = [
    "look.connected": "Connected", "look.connecting": "Connecting", "look.disconnecting": "Disconnecting",
    "look.idle": "Not connected", "look.offline": "No network", "look.blocked": "Paused",
    "look.auth_failed": "Sign-in failed", "look.keyring": "Action needed", "look.error": "Error",
    "menu.not_running": "Not running", "menu.connect": "Connect", "menu.disconnect": "Disconnect",
    "menu.open": "Open Uni VPN", "menu.settings": "Settings", "menu.quit": "Quit Uni VPN",
    "menu.about": "About Uni VPN", "menu.hide": "Hide Uni VPN", "menu.edit": "Edit", "menu.undo": "Undo",
    "menu.redo": "Redo", "menu.cut": "Cut", "menu.copy": "Copy", "menu.paste": "Paste",
    "menu.select_all": "Select All", "menu.window": "Window", "menu.minimize": "Minimize", "menu.close": "Close",
    "menu.background_off": "Uni VPN was off after you signed in",
    "menu.background_hint": "So it starts on its own, allow Uni VPN and uni-vpn-core in the background.",
    "menu.background_open": "Open Settings", "menu.not_now": "Not Now",
]
func t(_ key: String) -> String { texts[key] ?? key }

// What the window shows while nothing answers, instead of a blank page (showDown).
let downPage = "<!doctype html><meta charset=\"utf-8\"><meta name=\"color-scheme\" content=\"light dark\"><style>"
    + "body{margin:0;height:100vh;display:flex;align-items:center;justify-content:center;"
    + "background:#f4f5f7;color:#6e6e73;font:15px -apple-system,system-ui,sans-serif}"
    + "@media (prefers-color-scheme:dark){body{background:#141416;color:#9a9aa3}}</style><p>{}</p>"

// The background-items hint (askBackgroundIfOff) comes when the service cannot run, so it cannot
// send it: the same texts as uni_vpn/locales, in the first of the user's languages that has them
// (as internal/i18n Negotiate picks the menus' language).
func backgroundTexts() -> [String: String] {
    var code = "en"
    for tag in Locale.preferredLanguages {
        let parts = tag.lowercased().replacingOccurrences(of: "_", with: "-").split(separator: "-").map(String.init)
        guard let base = parts.first else { continue }
        if base == "zh" {
            let hant = !parts.contains("hans") && parts.contains(where: { ["hant", "tw", "hk", "mo"].contains($0) })
            code = hant ? "zh-hant" : "zh-hans"
            break
        }
        if ["en", "de", "fr", "es"].contains(base) {
            code = base
            break
        }
    }
    let all: [String: [String]] = [
        "de": ["Uni VPN war nach der Anmeldung aus",
               "Damit es von selbst startet, erlaube Uni VPN und uni-vpn-core im Hintergrund.",
               "Einstellungen öffnen", "Nicht jetzt"],
        "fr": ["Uni VPN était arrêté après votre connexion",
               "Pour qu’il démarre tout seul, autorisez Uni VPN et uni-vpn-core en arrière-plan.",
               "Ouvrir les réglages", "Plus tard"],
        "es": ["Uni VPN estaba apagado al iniciar sesión",
               "Para que se inicie solo, permite Uni VPN y uni-vpn-core en segundo plano.",
               "Abrir Ajustes", "Ahora no"],
        "zh-hans": ["登录后 Uni VPN 没有运行", "要让它自动启动，请允许 Uni VPN 和 uni-vpn-core 在后台运行。",
                    "打开设置", "以后"],
        "zh-hant": ["登入後 Uni VPN 沒有執行", "若要讓它自動啟動，請允許 Uni VPN 和 uni-vpn-core 在背景執行。",
                    "打開設定", "以後"],
    ]
    let keys = ["menu.background_off", "menu.background_hint", "menu.background_open", "menu.not_now"]
    return Dictionary(uniqueKeysWithValues: zip(keys, all[code] ?? []))
}

final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, NSMenuDelegate {
    var window: NSWindow?
    var webView: WKWebView?
    // The page last asked for: a load that fails (service starting) is tried again as that page.
    var target = URL(string: "?app=1", relativeTo: base)!.absoluteURL
    let statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    let menu = NSMenu()
    let stateItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    let toggleItem = NSMenuItem(title: t("menu.connect"), action: #selector(AppDelegate.toggle), keyEquivalent: "")
    var status = Status()
    var pending: String?
    var launched = false
    var misses = 0
    var lastStart = Date.distantPast
    var repairSeen = Date.distantPast  // when the service last said that Repair runs
    var program: String?
    var seen: String?
    var restarting = false
    var failed: String?  // the program that did not open: tried again after the next update
    var setupStarted = false
    var askedBackground = false
    var askedGuard = false
    // The window loads the status port's page only once status.json says the id in the
    // instance file (or without the file, as before, once this account is set up): another
    // account may run anything on the port. shown is what the window has instead: nil (that
    // page), "" (nothing), or the page that says another account holds the port.
    var instance = readInstance(nil)
    lazy var allowed: Bool = instance == nil && isSetUp()
    var shown: String?
    var down = false  // shown is the "Not running" note (showDown)
    var loadFailed = false  // the page's last load failed (nothing answered)

    func applicationDidFinishLaunching(_ note: Notification) {
        // Started by the copy it replaces after an update: that one quits first.
        let after = argument("--after").flatMap { pid_t($0) }
        if let after = after {
            for _ in 0..<100 where kill(after, 0) == 0 { usleep(100_000) }
        }
        // One menu bar item: the login item and the installer's "open" can start a second copy
        // at the same moment. The newer one hands its page to the older one and quits. This copy
        // listens before it decides, so that a page handed over meanwhile is not lost.
        DistributedNotificationCenter.default().addObserver(forName: showNote, object: nil, queue: .main) { [weak self] note in
            self?.show(note.object as? String ?? "")
        }
        let me = NSRunningApplication.current
        let older = NSRunningApplication.runningApplications(withBundleIdentifier: Bundle.main.bundleIdentifier ?? "")
            .filter { $0 != me && !$0.isTerminated && $0.processIdentifier != after }
            .first { other in
                // The login item has no launchDate (launchd starts it, not LaunchServices): then the
                // process id decides, the same way in both copies, so that exactly one stays.
                guard let a = other.launchDate, let b = me.launchDate, a != b else {
                    return other.processIdentifier < me.processIdentifier
                }
                return a < b
            }
        if let older = older {
            if !CommandLine.arguments.contains("--hidden") || pending != nil {
                DistributedNotificationCenter.default().postNotificationName(
                    showNote, object: pending ?? "", userInfo: nil, deliverImmediately: true)
                older.activate(options: [])
            }
            exit(0)
        }
        buildMenus()
        stateItem.isEnabled = false
        toggleItem.target = self
        menu.autoenablesItems = false  // else isEnabled does nothing: Connect while it cannot
        menu.delegate = self
        statusItem.menu = menu
        render()
        poll()
        // Common modes: the poll also runs while an alert or the menu is up.
        let timer = Timer(timeInterval: 3, repeats: true) { [weak self] _ in self?.poll() }
        RunLoop.main.add(timer, forMode: .common)
        launched = true
        program = stamp(Bundle.main.bundlePath)
        if !CommandLine.arguments.contains("--hidden") || pending != nil {
            show(pending ?? "")
        }
    }

    func item(_ title: String, _ action: Selector, _ key: String) -> NSMenuItem {
        let entry = NSMenuItem(title: title, action: action, keyEquivalent: key)
        entry.target = self
        return entry
    }

    // The menu bar item's menu and the app's main menu, again whenever the language changes.
    // Without an Edit menu, Cmd+C/V/X/A do nothing in the page's text fields.
    func buildMenus() {
        menu.removeAllItems()
        menu.addItem(stateItem)
        menu.addItem(toggleItem)
        menu.addItem(.separator())
        menu.addItem(item(t("menu.open"), #selector(openMain), ""))
        menu.addItem(item(t("menu.settings") + "…", #selector(openSettings), ","))
        menu.addItem(.separator())
        menu.addItem(item(t("menu.quit"), #selector(quit), "q"))
        let main = NSMenu()
        let appMenu = NSMenu()
        appMenu.addItem(withTitle: t("menu.about"), action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: "")
        appMenu.addItem(.separator())
        appMenu.addItem(item(t("menu.settings") + "…", #selector(openSettings), ","))
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: t("menu.hide"), action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(.separator())
        appMenu.addItem(item(t("menu.quit"), #selector(quit), "q"))
        let editMenu = NSMenu(title: t("menu.edit"))
        editMenu.addItem(withTitle: t("menu.undo"), action: Selector(("undo:")), keyEquivalent: "z")
        editMenu.addItem(withTitle: t("menu.redo"), action: Selector(("redo:")), keyEquivalent: "Z")
        editMenu.addItem(.separator())
        editMenu.addItem(withTitle: t("menu.cut"), action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        editMenu.addItem(withTitle: t("menu.copy"), action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        editMenu.addItem(withTitle: t("menu.paste"), action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        editMenu.addItem(withTitle: t("menu.select_all"), action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        let windowMenu = NSMenu(title: t("menu.window"))
        windowMenu.addItem(withTitle: t("menu.minimize"), action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        windowMenu.addItem(withTitle: t("menu.close"), action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        for sub in [appMenu, editMenu, windowMenu] {
            let holder = NSMenuItem()
            holder.submenu = sub
            main.addItem(holder)
        }
        NSApp.mainMenu = main
        NSApp.windowsMenu = windowMenu
    }

    // --- window ---------------------------------------------------------------

    func show(_ page: String) {
        if window == nil {
            let config = WKWebViewConfiguration()
            config.applicationNameForUserAgent = "UniVPN"
            // Nothing of the page on disk: WebKit's cache keeps an otpauth link's key (#otpauth=),
            // also after uninstall. The page stores nothing. What earlier versions kept goes.
            config.websiteDataStore = .nonPersistent()
            let library = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library")
            let id = Bundle.main.bundleIdentifier ?? "de.davidvinu.uni-vpn.app"
            for old in ["Caches/\(id)/WebKit", "WebKit/\(id)"] {
                try? FileManager.default.removeItem(at: library.appendingPathComponent(old))
            }
            let view = WKWebView(frame: NSRect(origin: .zero, size: windowSize), configuration: config)
            view.navigationDelegate = self
            view.uiDelegate = self
            let win = NSWindow(contentRect: NSRect(origin: .zero, size: windowSize),
                               styleMask: [.titled, .closable, .miniaturizable], backing: .buffered, defer: false)
            win.title = "Uni VPN"
            win.contentView = view
            win.isReleasedWhenClosed = false
            win.delegate = self
            win.center()
            win.setFrameAutosaveName("UniVPN")
            window = win
            webView = view
        }
        instance = readInstance(instance)
        if let file = instance, !file.page.isEmpty {
            allowed = false
            showInstead(file.page)
        }
        load(page)
        // A Dock icon while the window is open, like Tailscale.
        NSApp.setActivationPolicy(.regular)
        if let win = window { fit(win) }
        window?.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    // The window cannot be resized: on a short screen (13" Mac with "Larger Text") it gets only
    // as tall as the screen's free area and the page scrolls. Also for a frame saved on a bigger
    // screen: shorter, and back on the screen. On a tall screen it stays as it is.
    func fit(_ win: NSWindow) {
        guard let screen = win.screen ?? NSScreen.main ?? NSScreen.screens.first else { return }
        let area = screen.visibleFrame  // without the menu bar and the Dock
        var frame = win.frameRect(forContentRect: NSRect(origin: .zero, size: windowSize))
        frame.size.height = min(frame.height, area.height)
        frame.origin.x = max(min(win.frame.minX, area.maxX - frame.width), area.minX)
        frame.origin.y = max(min(win.frame.maxY, area.maxY) - frame.height, area.minY)  // the top stays
        if frame != win.frame { win.setFrame(frame, display: true) }
    }

    // page: "" (as it is), "#main", "#settings", or "&user=ab123&university=ethz" from setup.
    func load(_ page: String) {
        guard let view = webView else { return }
        if shown == nil, let current = view.url, current.host == base.host, current.port == base.port, page.isEmpty || page.hasPrefix("#") {
            // As a string, never as code: other apps can ask for a page too (showNote).
            if !page.isEmpty, let json = try? JSONSerialization.data(withJSONObject: [page]),
               let list = String(data: json, encoding: .utf8) {
                view.evaluateJavaScript("location.hash = \(list)[0]")
            }
            return
        }
        // Nothing shown (a load that failed): "as it is" is the page asked for last (Settings,
        // setup's prefill), not the main page.
        if !page.isEmpty, let url = URL(string: "?app=1" + page, relativeTo: base) { target = url.absoluteURL }
        if allowed {
            shown = nil
            down = false
            view.load(URLRequest(url: target))
        } else if misses >= 2 && (shown == nil || shown == "") {
            showDown()  // until this account's uni-vpn answers (check)
        } else if shown == nil {
            showInstead("")  // until this account's uni-vpn answers (check)
        }
    }

    // Whether what answers on the port is this account's uni-vpn (next.reachable: it answered).
    func check(_ next: Status) {
        instance = readInstance(instance)
        guard let file = instance else { return guardWindow(isSetUp(), nil) }
        let ours = next.reachable && !file.id.isEmpty && next.instance == file.id
        if !file.page.isEmpty {
            guardWindow(false, file.page)
        } else if ours {
            guardWindow(true, nil)
        } else if next.reachable {
            guardWindow(false, "")  // not this account's uni-vpn: nothing of it
        } else {
            guardWindow(false, nil)  // nothing answers (a restart): the page stays, nothing loads
        }
    }

    func guardWindow(_ allowed: Bool, _ instead: String?) {
        let was = self.allowed
        self.allowed = allowed
        guard let view = webView else { return }
        if let instead = instead, instead != shown, !(instead.isEmpty && down) {
            // The note (noteDown) stands for the blank page: replacing it every poll flickers.
            showInstead(instead)
        } else if allowed && !was && shown != nil && windowOpen {
            shown = nil
            down = false
            view.load(URLRequest(url: target))  // this account's again: the page asked for last
        }
    }

    func showInstead(_ instead: String) {
        shown = instead
        down = false
        if instead.isEmpty {
            webView?.load(URLRequest(url: URL(string: "about:blank")!))
        } else {
            webView?.loadHTMLString(instead, baseURL: nil)
        }
    }

    // Nothing answers for two polls and the window has nothing (or a failed load): a short note
    // instead of a blank window; the page as soon as it answers.
    func noteDown() {
        guard let view = webView else { return }
        if down {
            guard status.reachable, windowOpen else { return }
            shown = nil
            down = false
            view.load(URLRequest(url: target))
        } else if misses >= 2 && (shown == "" || (shown == nil && loadFailed)) {
            showDown()
        }
    }

    func showDown() {
        let text = t("menu.not_running").replacingOccurrences(of: "&", with: "&amp;").replacingOccurrences(of: "<", with: "&lt;")
        showInstead(downPage.replacingOccurrences(of: "{}", with: text))
        down = true
    }

    func windowWillClose(_ note: Notification) {
        NSApp.setActivationPolicy(.accessory)
    }

    // Open, also when minimized or hidden with Cmd+H (isVisible is false then): the Dock icon
    // shows exactly while the window is open.
    var windowOpen: Bool { NSApp.activationPolicy() == .regular }

    func applicationShouldHandleReopen(_ app: NSApplication, hasVisibleWindows: Bool) -> Bool {
        show("")
        return true
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ app: NSApplication) -> Bool { false }

    // uni-vpn://settings, uni-vpn://open?user=ab123 (from "uni-vpn app" and the installer), and
    // otpauth:// links (the MFA portal's "follow this link"), whose key the assistant reads.
    func application(_ app: NSApplication, open urls: [URL]) {
        for url in urls {
            let page: String
            switch url.scheme?.lowercased() {
            case "uni-vpn":
                page = url.host == "settings" ? "#settings" : (url.query.map { "&" + $0 } ?? "")
            case "otpauth":
                page = "#otpauth=" + (url.absoluteString.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? "")
            default:
                continue
            }
            if launched { show(page) } else { pending = page }
        }
    }

    // Links to anything but the page itself (MFA portal) open in the default browser.
    @objc(webView:decidePolicyForNavigationAction:decisionHandler:)
    func webView(_ view: WKWebView, decidePolicyFor action: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        // What the window shows instead (showInstead); the status port's page only while allowed
        // (the page reloads itself).
        if action.request.url?.scheme == "about" {
            decisionHandler(.allow)
            return
        }
        if let url = action.request.url, url.host == base.host, url.port == base.port, !allowed {
            decisionHandler(.cancel)
            return
        }
        if let url = action.request.url, url.host != "127.0.0.1" && url.host != "localhost" {
            // Only web links: another scheme (a file, an app's own) would run without the browser's question.
            if ["http", "https"].contains(url.scheme?.lowercased() ?? "") { NSWorkspace.shared.open(url) }
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    @objc(webView:createWebViewWithConfiguration:forNavigationAction:windowFeatures:)
    func webView(_ view: WKWebView, createWebViewWith config: WKWebViewConfiguration, for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let url = action.request.url { NSWorkspace.shared.open(url) }
        return nil
    }

    // "Choose picture" in the sign-in code guide: WKWebView shows no file picker by itself.
    @objc(webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:)
    func webView(_ view: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.allowedContentTypes = [.image]
        panel.directoryURL = FileManager.default.urls(for: .desktopDirectory, in: .userDomainMask).first
        if let win = window {
            panel.beginSheetModal(for: win) { completionHandler($0 == .OK ? panel.urls : nil) }
        } else {
            panel.begin { completionHandler($0 == .OK ? panel.urls : nil) }
        }
    }

    // The page has an otpauth link's key now: a page loaded again (its process ended, a retry
    // below) does not offer it once more.
    @objc(webView:didCommitNavigation:)
    func webView(_ view: WKWebView, didCommit nav: WKNavigation!) {
        if view.url?.host == base.host, view.url?.port == base.port { loadFailed = false }
        guard view.url?.host == base.host, view.url?.port == base.port, target.fragment?.hasPrefix("otpauth=") == true,
              var parts = URLComponents(url: target, resolvingAgainstBaseURL: false) else { return }
        parts.fragment = nil
        if let url = parts.url { target = url }
    }

    // The daemon is still starting (login) or restarting (update): try again shortly.
    @objc(webView:didFailProvisionalNavigation:withError:)
    func webView(_ view: WKWebView, didFailProvisionalNavigation nav: WKNavigation!, withError error: Error) {
        let failure = error as NSError
        if failure.domain == NSURLErrorDomain && failure.code != NSURLErrorCancelled { loadFailed = true }
        DispatchQueue.main.asyncAfter(deadline: .now() + 2) { [weak self] in
            guard let self = self, self.windowOpen, self.shown == nil else { return }
            view.load(URLRequest(url: self.target))  // the page asked for (Settings), not the main one
        }
    }

    // --- menu bar -------------------------------------------------------------

    func menuWillOpen(_ menu: NSMenu) { poll() }

    func render() {
        let symbol = status.state == "connected" ? "shield.fill" : "shield"
        let image = NSImage(systemSymbolName: symbol, accessibilityDescription: "Uni VPN")
        image?.isTemplate = true
        statusItem.button?.image = image
        statusItem.button?.appearsDisabled = !status.reachable
        if status.menu.contains(where: { texts[$0.key] != $0.value }) {
            texts.merge(status.menu) { _, new in new }
            buildMenus()
        }
        let label = status.reachable ? texts["look." + status.state] ?? status.state : t("menu.not_running")
        statusItem.button?.toolTip = "Uni VPN: " + label
        stateItem.title = label
        toggleItem.title = t(status.on ? "menu.disconnect" : "menu.connect")
        toggleItem.isEnabled = status.reachable && status.state != "disconnecting"
    }

    func poll() {
        let languages = Locale.preferredLanguages.joined(separator: ",")
        var parts = URLComponents(url: base.appendingPathComponent("status.json"), resolvingAgainstBaseURL: false)!
        // shell=1: this app restarts itself after updates (restartIfUpdated).
        parts.queryItems = [URLQueryItem(name: "menu", value: languages), URLQueryItem(name: "shell", value: "1")]
        var request = URLRequest(url: parts.url!)
        request.cachePolicy = .reloadIgnoringLocalCacheData
        request.timeoutInterval = 3
        URLSession.shared.dataTask(with: request) { [weak self] data, response, _ in
            var next = Status()
            // Only a 200: the uni-vpn of another account on this Mac answers 403 (with JSON).
            if (response as? HTTPURLResponse)?.statusCode == 200, let data = data,
               let json = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] {
                next.state = json["state"] as? String ?? "unknown"
                next.busy = json["busy"] as? Bool ?? false
                next.repairing = json["repairing"] as? Bool ?? false
                next.menu = json["menu"] as? [String: String] ?? [:]
                next.instance = json["instance"] as? String ?? ""
                next.messageId = json["message_id"] as? String ?? ""
                next.reachable = true
            }
            DispatchQueue.main.async {
                guard let self = self else { return }
                self.check(next)
                let latest = self.allowed ? next : Status()  // else the menu says "Not running"
                if latest.repairing { self.repairSeen = Date() }
                self.status = latest
                self.render()
                if latest.reachable && latest.messageId == "guard_missing" { self.askGuardIfOff() }
                self.startServiceIfDown()
                self.noteDown()
                self.restartIfUpdated()
            }
        }.resume()
    }

    // After an update the new version takes over without a window, once this one's window is
    // closed (Chrome, Tailscale). The same file twice in a row: the update is complete.
    func restartIfUpdated() {
        var app = currentApp()
        let me = resolved(Bundle.main.bundlePath)
        // A rollback removed the updated app this one runs from: the installed one takes over.
        if app == me && stamp(me) == nil { app = resolved("/Applications/Uni VPN.app") }
        let now = stamp(app)
        let changed = now != nil && (app != me || now != program) && now == seen && now != failed
        seen = now
        guard changed, !restarting, !windowOpen else { return }
        restarting = true
        let config = NSWorkspace.OpenConfiguration()
        config.createsNewApplicationInstance = true
        config.activates = false
        config.arguments = ["--hidden", "--after", String(getpid())]
        NSWorkspace.shared.openApplication(at: URL(fileURLWithPath: app), configuration: config) { started, _ in
            DispatchQueue.main.async {
                if started != nil { exit(0) }
                // Stays as it is; tried again after the next update.
                self.failed = now
                self.restarting = false
            }
        }
    }

    // Nobody should need a terminal: a stopped service is started again from here. Not while
    // Repair restarts it: its setup boots the service out and fails if it is loaded again first.
    func startServiceIfDown() {
        misses = status.reachable ? 0 : misses + 1
        guard misses >= 2, Date().timeIntervalSince(lastStart) > 60, Date().timeIntervalSince(repairSeen) > 60 else { return }
        lastStart = Date()
        let domain = "gui/\(getuid())"
        let plist = agentPlist
        if setUpIfMissing() { return }
        askBackgroundIfOff(plist)
        for args in [["bootstrap", domain, plist], ["kickstart", domain + "/de.davidvinu.uni-vpn"]] {
            let task = Process()
            task.executableURL = URL(fileURLWithPath: "/bin/launchctl")
            task.arguments = args
            task.standardOutput = FileHandle.nullDevice
            task.standardError = FileHandle.nullDevice
            try? task.run()
            task.waitUntilExit()
        }
    }

    // The service is set up but not running. If "Allow in the Background" is off for it or for
    // this app's login item (System Settings > General > Login Items), launchd starts neither at
    // login and refuses launchctl too. As Apple advises for such login items, ask macOS, say so
    // and open that page, like Dropbox and Tailscale. Once per launch; macOS 12 and earlier have
    // no such switch.
    func askBackgroundIfOff(_ plist: String) {
        guard #available(macOS 13, *), !askedBackground else { return }
        let agents = NSHomeDirectory() + "/Library/LaunchAgents/"
        let off = [plist, agents + "de.davidvinu.uni-vpn.app.plist"].contains {
            SMAppService.statusForLegacyPlist(at: URL(fileURLWithPath: $0)) == .requiresApproval
        }
        guard off else { return }
        askedBackground = true
        // In the user's language: the service, which sends the texts, is not running.
        let say = { (key: String) in backgroundTexts()[key] ?? t(key) }
        askLoginItems(say("menu.background_off"), say("menu.background_hint"),
                      say("menu.background_open"), say("menu.not_now"))
    }

    // A standard account whose guard of the proxy rule does not run (msg.guard_missing,
    // docs/mac-guard.md): when "Allow in the Background" is off for the guard (an administrator
    // switched it off in Login Items), launchd refuses to start it and Repair cannot help. Say
    // so and open that page, once per launch. The service runs, so it sent the texts.
    func askGuardIfOff() {
        guard #available(macOS 13, *), !askedGuard else { return }
        let plist = URL(fileURLWithPath: "/Library/LaunchDaemons/de.davidvinu.uni-vpn.guard.plist")
        guard SMAppService.statusForLegacyPlist(at: plist) == .requiresApproval else { return }
        askedGuard = true
        askLoginItems(t("menu.guard_off"), t("menu.guard_hint"), t("menu.background_open"), t("menu.not_now"))
    }

    // An alert whose first button opens System Settings > General > Login Items.
    @available(macOS 13, *)
    func askLoginItems(_ title: String, _ hint: String, _ open: String, _ later: String) {
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = hint
        alert.addButton(withTitle: open)
        alert.addButton(withTitle: later)
        let answer: (NSApplication.ModalResponse) -> Void = { response in
            if response == .alertFirstButtonReturn { SMAppService.openSystemSettingsLoginItems() }
        }
        if let win = window, win.isVisible {
            alert.beginSheetModal(for: win, completionHandler: answer)
        } else {
            // Started hidden at login: not the active app, so the alert would open behind other
            // windows and the menu bar icon would wait for it unseen. Not inside the poll's
            // main-queue block: the queue's later blocks (each poll, the toggle) would wait for it.
            RunLoop.main.perform {
                NSApp.activate(ignoringOtherApps: true)
                alert.window.level = .floating
                answer(alert.runModal())
            }
        }
    }

    // Not set up for this user: the installer only sets up whoever is signed in at the time
    // (not nobody, not another account on this Mac). The package's uni-vpn-open does it, once
    // per launch; it shows its own message if it fails.
    func setUpIfMissing() -> Bool {
        let files = FileManager.default
        guard !isSetUp() else { return false }
        if setupStarted { return true }
        // The updated app next to the core has no uni-vpn-open; the installed one does.
        let opener = [Bundle.main.bundlePath, "/Applications/Uni VPN.app"]
            .map { $0 + "/Contents/Resources/uni-vpn-open" }
            .first { files.isExecutableFile(atPath: $0) }
        guard let path = opener else { return false }
        setupStarted = true
        DispatchQueue.global().async {
            let task = Process()
            task.executableURL = URL(fileURLWithPath: path)
            task.standardOutput = FileHandle.nullDevice
            task.standardError = FileHandle.nullDevice
            try? task.run()
            task.waitUntilExit()
        }
        return true
    }

    @objc func toggle() {
        var request = URLRequest(url: base.appendingPathComponent(status.on ? "api/disconnect" : "api/connect"))
        request.httpMethod = "POST"
        request.setValue("1", forHTTPHeaderField: "X-Uni-VPN")
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = Data("{}".utf8)
        URLSession.shared.dataTask(with: request) { [weak self] _, _, _ in
            DispatchQueue.main.async { self?.poll() }
        }.resume()
    }

    @objc func openMain() { show("#main") }
    @objc func openSettings() { show("#settings") }
    @objc func quit() { NSApp.terminate(nil) }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.accessory)
app.run()
