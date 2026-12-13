# uni-vpn

Uni VPN opens your university's websites from home, as if you were on campus. Everything else
on your computer keeps its normal internet connection. It works with universities that use the
Cisco VPN (Cisco AnyConnect or Cisco Secure Client), and connects by itself when you open a
university website.

## Install

Download the file for your device and open it:

| Device | Download |
|---|---|
| Mac | [uni-vpn.pkg](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn.pkg) |
| Windows | [uni-vpn-setup.exe](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn-setup.exe) |
| Ubuntu, Debian, Mint | [uni-vpn.deb](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn.deb), with an ARM processor [uni-vpn-arm64.deb](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn-arm64.deb) |
| Fedora | [uni-vpn.rpm](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn.rpm), with an ARM processor [uni-vpn-arm64.rpm](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn-arm64.rpm) |
| Android | [uni-vpn.apk](https://github.com/DavidVinu/uni-vpn/releases/latest/download/uni-vpn.apk) |

On a Mac, if it says the file "cannot be opened": open System Settings, Privacy & Security, and
click "Open Anyway". On Windows, if the browser blocks the file: keep it from the browser's
downloads (Edge: "…" next to the file, "Keep", "Show more", "Keep anyway"; Chrome: click the
file, "Download suspicious file"); if a blue box appears: click "More info", then "Run anyway". On Linux, open **Uni VPN** from your apps when the installation
is done. On Android, if it asks: allow your browser to install apps. Chromebooks are not
supported yet.

A window opens and asks for your university, your user name and your password. When it says
"All set", close and reopen your browser once. That's it. On a Mac set up with an older
version, a standard (not administrator) account asks you once to click **Repair**: the Mac then
asks for an administrator's name and password, because only administrators may change the
network settings.

## Use

There is nothing to click: open a university website and Uni VPN connects by itself. After 15
minutes without use it disconnects again.

The shield icon in the menu bar (Mac), next to the clock (Windows) or in the panel (Linux) shows
whether it is connected. Click it to connect, disconnect or open Settings. You can also open
**Uni VPN** from the Start menu, Launchpad or app list. Settings holds your university, user
name, password, second factor and the websites that go through the university.

Uni VPN keeps itself up to date. There is nothing to do.

To remove it: on a Mac, drag **Uni VPN** from Applications to the Trash. On Windows, open
Settings, Apps, click **Uni VPN** and Uninstall. On Linux, remove **Uni VPN** in your app store.
Your browser settings go back to how they were.

If something goes wrong, the app says what happened in one sentence and shows a button that fixes
it, for example **Update password** or **Repair**.

## Second factor

Some universities ask for a one-time code from an app on your phone. So that Uni VPN can sign in
without asking you each time, your computer gets its own code generator, like a second phone. Your
phone keeps working as before.

At Heidelberg it takes one code: type the code your authenticator app shows, and Uni VPN signs in
with it, adds itself on the university's security page and tests itself. If the page wants a second
code, the window asks for the next one. No Cisco VPN and no campus network needed.

Elsewhere, or if you prefer to do it by hand, the setup window walks you through your
university's security page, one picture per step. At Heidelberg:

1. On the university network, or with the Cisco VPN connected, open https://mfa.uni-heidelberg.de
   and sign in.
2. Under "Soft-Token (zeitbasiert)" click "Einrichten", give it a name, then "Weiter".
3. Take a screenshot of the QR code and drop or paste it into the Uni VPN window. (Clicking the
   page's `otpauth://` link opens Uni VPN with the key; copying that line works too.)
4. Click "Weiter" and "Testen", type the six-digit code Uni VPN shows, then "Absenden" and
   "Abschließen".

With Duo, confirm the request on your phone. Without a second factor there is nothing to do.

## More than one computer

Set up Uni VPN once and your other computers take over everything, including the second factor.
On the computer that already works, open Settings and click **Add a device**. On the new one, click
**Use settings from another device** in the setup window. Scan the QR code with either one, or click
**Enter a code instead** and type the code.

Changes you make later reach your other computers by themselves. To take a computer out, click
**Remove** next to it in Settings. Your settings travel encrypted; only your own computers can read
them.

## When something does not work

| What you see | What to do |
|---|---|
| "Your university did not accept the password" | Click **Update password** and type it again. |
| "The one-time code was not accepted" | Turn on "Set time automatically" in your computer's date and time settings, then click **Try again**. If it still fails, click **Update sign-in code** and set it up again. |
| "No setup key saved yet" | Click **Update sign-in code**. |
| "Confirm the sign-in request on your phone in time" | Click **Try again** and confirm the request on your phone. |
| "Waiting a few seconds for a new one-time code" | Nothing, it continues by itself. |
| "Paused while Cisco Secure Client is connected" | Nothing: the websites open through the Cisco VPN. Once you disconnect it, Uni VPN continues by itself. |
| "No internet" | On hotel, train or café Wi-Fi, open any website and accept the Wi-Fi's sign-in page. Uni VPN continues by itself. |
| "Your saved passwords are locked" | Sign out of your computer and back in, then click **Try again**. |
| "Part of Uni VPN is missing" or "missing a permission" | Click **Repair**, and click Yes or enter your computer's password if it asks (on a Mac with a standard account, an administrator's name and password). |
| Mac: "Uni VPN needs an administrator of this Mac once more" | Click **Repair**, and let an administrator enter their name and password. If the Mac says Uni VPN may not run in the background, an administrator switches de.davidvinu.uni-vpn.guard and uni-vpn-core on again in System Settings, General, Login Items, then click **Repair**. |
| "Another program is in the way" or "Uni VPN is not running" | Restart the computer. |
| "Your university signs in through a web page" | Uni VPN cannot do that yet. Use the Cisco VPN for now. |
| A university page does not load the first time after a break | Reload the page. |
| A university page opens without the VPN, for example a login page instead of the content | Close the browser completely and open it again. |
| A page keeps loading for minutes | It needs one more university address. Ask someone who knows computers to look at "For helpers" below. |

## For helpers

Everything below is for people who are comfortable with technical details.

### Command line

The app does everything; the `uni-vpn` command does the same in a terminal. Setup puts it in
`~/.local/bin` (Linux), `/opt/homebrew/bin`, `/usr/local/bin` or `~/.local/bin` (macOS) or
`%LOCALAPPDATA%\uni-vpn\bin` (Windows, new terminals only). It runs `bin/uni-vpn-core`
(Windows: `bin\uni-vpn-core.exe`) in `~/Library/Application Support/uni-vpn/app` (macOS),
`~/.local/share/uni-vpn/app` (Linux) or `%ProgramFiles%\uni-vpn` (Windows), which takes the same
commands when `uni-vpn` is not on the `PATH`.

| What | Command |
|---|---|
| Version | `uni-vpn --version` |
| Open the window, or its Settings | `uni-vpn app`, `uni-vpn app --settings` |
| Update now (it updates itself anyway) | `uni-vpn update` |
| Repair (what the app's Repair button runs) | `uni-vpn setup --no-browser --repair` |
| Remove (also resets the proxy setting) | `uni-vpn uninstall`; on Windows rather Settings, Apps, **Uni VPN**, Uninstall |
| Log (paste it into an issue) | Settings, **Log** in the app, or `daemon.log` in `~/Library/Logs/uni-vpn` (macOS), `~/.local/state/uni-vpn` (Linux) or `%LOCALAPPDATA%\uni-vpn\logs` (Windows) |

### Troubleshooting details

| Symptom | Cause | Fix |
|---|---|---|
| Browser: `ERR_PROXY_CONNECTION_FAILED` or "proxy refused the connection" | service not running, or tunnel in an error state | the app's message and button; otherwise the log |
| A university page loads without the VPN | the browser has not read the proxy rule | restart the browser; the system's proxy settings should name `http://127.0.0.1:1081/proxy.pac` as automatic configuration |
| Sign-in fails with the right password | the gateway asks for something openconnect cannot answer non-interactively | check the log, open an issue |
| Windows: "missing a permission" | the service runs without elevation, Wintun needs it | Repair in the app registers the account's scheduled task ("uni-vpn-" and the account's SID) again, with highest privileges |
| Mac, standard account: "needs an administrator of this Mac once more" (`msg.guard_missing`) | the guard of the proxy rule (docs/mac-guard.md) is not running or is older than this core's | Repair puts it in place with an administrator's password; switched off under Login Items, an administrator switches it on first |
| The page is there but the tab keeps loading for minutes | the page embeds something from another university host that is not on the list | in the browser's developer tools, under Network, find the host with `ERR_CONNECTION_TIMED_OUT` and add it under Settings, Websites |
| Firefox: a university page loads without the VPN shortly after a hiccup | after a failed proxy attempt Firefox sends requests directly for 10 s | reload the page after a few seconds |
| Firefox: "server not found" for a university host that works in Chrome | Firefox resolves names locally, ahead of the proxy; the host exists only in the university DNS | in `about:config`, set `network.proxy.socks_remote_dns` to `true` |

### Installation details

The downloads are built by CI (`packaging/`, design in
`docs/superpowers/specs/2026-10-05-installers-design.md`). They bring the Go core
(`bin/uni-vpn-core`) and need no Python. The Mac package also brings openconnect and ocproxy
inside `/Applications/Uni VPN.app`, the Windows setup `openconnect.exe` with Wintun; the Linux
packages use the system's, and Python with GTK only for the app window.

The installer scripts (with Python) in a terminal: `irm https://raw.githubusercontent.com/DavidVinu/uni-vpn/main/get.ps1 | iex`
on Windows (PowerShell), or `./install.sh` from a downloaded copy on Linux and macOS.

What the installer adds when missing:

- Linux: `openconnect`, `ocproxy`, `secret-tool` and Python 3.11+ through apt, dnf, zypper
  or pacman (sudo asks for your password). On Arch, `ocproxy` comes from the AUR.
- macOS: Homebrew (it asks first), then `openconnect`, `ocproxy` and Python.
- Windows: Python 3.12 (python.org's embeddable package) and `openconnect.exe` with Wintun (built
  by uni-vpn's CI from OpenConnect's signed release), both inside uni-vpn's folder.

The assistant then asks one thing per step: your university, user name and password, the TOTP
secret if your university uses one (see "Second factor" above, with a live check code), done. Restart open browsers once afterwards.
Without a desktop (SSH), or with `--no-gui` (`-NoGui` on Windows), the same questions come
in the terminal.

At Heidelberg, `https://sogo.uni-heidelberg.de` and `https://elearning-med.uni-heidelberg.de`
now go through the university, along with `cip.dmed.uni-heidelberg.de`, which elearning-med
embeds for its statistics, the heiCO login at `heico.uni-heidelberg.de`, Moodle at
`https://moodle.uni-heidelberg.de`, the AI platform YoKI at `https://yoki.urz.uni-heidelberg.de`,
the Microsoft 365 license portal at `https://m365.urz.uni-heidelberg.de`, the people, institutions
and rooms search at `https://lsf.uni-heidelberg.de`, the phone book at
`https://telefonbuch.uni-heidelberg.de`, URZ's IT chatbot at
`https://heibot-it.urz.uni-heidelberg.de`, heiDOCS, the doctoral candidates' online file, at
`https://doktoranden.uni-heidelberg.de` and the web print portal at
`https://myprint.uni-heidelberg.de`. Everything else does not.
Once Uni VPN is set up, the security page `https://mfa.uni-heidelberg.de` goes through it too
(W-HS: `https://mfa.za.w-hs.de`), so a new phone's code generator can be added from home. When
Uni VPN cannot sign in, the page opens directly (on campus, or with the Cisco VPN). While the
university's VPN server cannot be reached, the listed websites open directly too: some
universities' servers cannot be reached from their own network (Halle, HS Flensburg).
For other universities the list starts empty. Domains go under Settings, Websites.

Without a desktop, `--university ID` (`-University ID` on Windows) picks the university, for
example `./install.sh --university ethz`.

### How the proxy rule reaches the browser

The service serves a rule at `http://127.0.0.1:1081/proxy.pac`: listed domains over
`127.0.0.1:1080`, everything else direct. The installer registers that address as the
system's automatic proxy configuration (GNOME and KDE settings on Linux, network settings on
macOS, Internet Options on Windows). Chrome, Edge and Firefox read it from there. On macOS
every network service has its own setting; one added later (a dock's Ethernet, an iPhone over
USB) gets the rule within a few minutes, and uninstalling turns it off again. Chrome, Edge
and Brave on Linux read the GNOME or KDE setting only on those desktops (and Cinnamon, MATE,
Budgie, Pantheon); on Xfce, LXQt and others they read the variable `auto_proxy`, so the
installer also sets it in `~/.profile` and `~/.xprofile`, from the next login on (the setup
assistant then says to sign out once). Uninstalling takes those lines out again. Without GNOME
or KDE settings at all, enter the address in Firefox's own proxy settings.

### Universities

| University | Gateway | Second factor | State |
|---|---|---|---|
| Heidelberg University | vpn-ac.uni-heidelberg.de | one-time code | tested end to end |
| ETH Zurich (staff) | sslvpn.ethz.ch | one-time code | profile only |
| ETH Zurich (students) | sslvpn.ethz.ch | one-time code | profile only |
| University of Bremen | vpn.uni-bremen.de | one-time code | profile only |
| University of Münster | vpn.uni-muenster.de | one-time code | profile only |
| Harvard FAS Research Computing | vpn.rc.fas.harvard.edu | one-time code | profile only |
| University of Marburg (staff) | vpn.uni-marburg.de | one-time code after the password | profile only |
| University of Marburg (students) | vpn.uni-marburg.de | one-time code after the password | profile only |
| Stanford University | su-vpn.stanford.edu | Duo push | profile only |
| University of Stuttgart (staff) | vpn.tik.uni-stuttgart.de | none | profile only |
| University of Stuttgart (students) | vpn.tik.uni-stuttgart.de | none | profile only |
| University of Bonn | unibn-vpn.uni-bonn.de | none | profile only |
| University of Mannheim | vpn.uni-mannheim.de | none | profile only |
| University of Kassel (staff) | univpn.uni-kassel.de | sign-in on a web page (SAML) | not supported yet |
| University of Kassel (students) | univpn.uni-kassel.de | sign-in on a web page (SAML) | not supported yet |
| Texas A&M University | connect.tamu.edu | Duo push | profile only |
| University of Central Florida | secure.vpn.ucf.edu | sign-in on a web page (SAML) | not supported yet |
| Ohio State University | vpn.service.osu.edu | Duo push | profile only |
| University of Texas at Austin | vpn.utexas.edu | sign-in on a web page (SAML) | not supported yet |
| Arizona State University | sslvpn.asu.edu | sign-in on a web page (SAML) | not supported yet |
| University of Florida | vpn.ufl.edu | Duo push | profile only |
| University of Minnesota | tc-vpn-1.vpn.umn.edu | Duo push | profile only |
| University of Illinois Urbana-Champaign | vpn.illinois.edu | Duo push | profile only |
| University of Georgia | remote.uga.edu | sign-in on a web page (SAML) | not supported yet |
| University of North Carolina at Chapel Hill | vpn.unc.edu | sign-in on a web page (SAML) | not supported yet |
| North Carolina State University (faculty and staff) | vpn.ncsu.edu | Duo push | profile only |
| North Carolina State University (students) | vpn.ncsu.edu | Duo push | profile only |
| University of Waterloo | cn-vpn.uwaterloo.ca | Duo push | profile only |
| University of Ottawa (employees) | uovpn.uottawa.ca | Microsoft push | profile only |
| University of Ottawa (graduate students) | uovpn.uottawa.ca | Microsoft push | profile only |
| Carleton University | cuvpn.carleton.ca | sign-in on a web page (SAML) | not supported yet |
| University of Hong Kong (staff) | vpn2fa.hku.hk | one-time code | profile only |
| University of Hong Kong (students) | vpn2fa.hku.hk | one-time code | profile only |
| University of Granada | vpn.ugr.es | one-time code | profile only |
| Martin Luther University Halle-Wittenberg | vpn.uni-halle.de | none | profile only |
| Flensburg University of Applied Sciences (students) | vpn.hs-flensburg.de | none | profile only |
| Westphalian University of Applied Sciences | vpn-gateway.w-hs.de | one-time code | profile only |
| Offenburg University of Applied Sciences | vpn.hs-offenburg.de | sign-in on a web page (SAML) | not supported yet |
| University of Hamburg | vpn.rrz.uni-hamburg.de | sign-in on a web page (SAML) | not supported yet |
| Friedrich Schiller University Jena | vpn.uni-jena.de | none | profile only |
| Bauhaus-Universität Weimar | vpngate.uni-weimar.de | none | profile only |
| TH Köln | vpn.th-koeln.de | sign-in on a web page (SAML) | not supported yet |
| Technische Hochschule Ulm | vpn.thu.de | none | profile only |
| TU Braunschweig | vpngate.tu-braunschweig.de | Duo push | profile only |
| Freie Universität Berlin | vpn.fu-berlin.de | sign-in on a web page (SAML) | not supported yet |
| University of Oxford | vpn.ox.ac.uk | sign-in on a web page (SAML) | not supported yet |

"Profile only" means the values come from the university's documentation, for some also from a
look at its login form, but nobody has logged in with uni-vpn yet. If it works for you, or if your
university is missing, open an issue or a pull request against `uni_vpn/universities.json`.
Not listed: choose "Not listed" in the setup assistant and enter the VPN address; uni-vpn reads
the gateway's login form and fills in what it can. Every value can be changed in
`config.toml`, for example:

```toml
university = "ethz"
user = "jdoe"
authgroup = "student-net"
username_suffix = "@student-net.ethz.ch"
```

### Platforms

| Platform | State |
|---|---|
| Ubuntu 24.04 (GNOME), Chrome and Firefox | tested end to end with a real login, see `docs/e2e.md` |
| Other Linux (Debian, Fedora, openSUSE, Arch; GNOME or KDE) | installer and unit tests only, no real login yet |
| macOS 14+ (Apple Silicon and Intel) | CI only (unit tests, keychain, installer dry run), checklist in `docs/macos-test.md` |
| Windows 10 and 11 (64-bit, Intel or AMD), Windows 11 on ARM | CI only (unit tests, Credential Manager, registry, Task Scheduler, installer dry run, install on an ARM runner), checklist in `docs/windows-test.md` |
| Android 10+ (64-bit) | CI only (build, lint, unit tests, emulator test against a real gateway), not in a store yet, see `docs/android.md` |
| iPhone, iOS 18+ | CI only (build, simulator tests against a real gateway), not in the App Store yet, see `docs/ios.md` |

### How it works

A small background service (the Go core, `bin/uni-vpn-core`; the terminal installer still runs
the Python one in `uni_vpn/`) offers the
VPN as a SOCKS5 proxy on `127.0.0.1:1080`. A PAC rule in the system proxy settings sends the
listed domains there and everything else directly. The Uni VPN app shows the state, connects
or disconnects by hand and holds the settings: a small window of its own around the page on
`http://127.0.0.1:1081/` (WKWebView on macOS, WebView2 on Windows, WebKitGTK on Linux), plus an
icon in the menu bar, notification area or panel that starts at login. The Mac and Windows
downloads bring it ready-built; the terminal installer builds it on the machine (`app/`,
`uni_vpn/desktop.py`). Without the app (no Swift compiler on macOS,
no WebKitGTK on Linux) the entry opens `http://127.0.0.1:1081/` in the browser instead.

- Linux and macOS: `openconnect --script-tun` with `ocproxy`, so the VPN never becomes a
  network interface. The tunnel needs no root, no routes and no DNS changes (on a Mac only the
  guard of the proxy rule runs as root, see below).
- Windows: openconnect has no `--script-tun` there, so it uses a Wintun adapter (needs
  administrator rights). The adapter gets an address but no gateway and no DNS, and its
  default route has metric 9000, so Windows itself never picks it. Only the daemon's own
  SOCKS server binds its connections to the tunnel address and asks the university DNS.

### What the machine notices

- One background process (`uni-vpn-core daemon`) with two local ports: 1080 (SOCKS5) and 1081
  (app and proxy rule). Both are reachable only from this machine. Any program on the
  machine could use `127.0.0.1:1080` as a proxy, and that is intended, for example
  `curl --socks5-hostname 127.0.0.1:1080`.
- The system's automatic proxy configuration points at the service. Programs that honour it
  (browsers, some mail clients) send only the listed domains through the university;
  everything else goes direct as before. Command line tools ignore the setting.
- Linux and macOS: no routes, no DNS. The tunnel runs entirely in user context and manages
  roughly 0.5 MB/s per connection (ocproxy, fixed 64 KB window). Enough for mail and Moodle;
  for large downloads the Cisco client is faster.
- macOS: the proxy setting is the computer's, and only administrators may change it. A small
  helper of root (`/Library/PrivilegedHelperTools/de.davidvinu.uni-vpn.guard`, a copy of the
  core started by launchd) switches the rule on only for the account at the screen, while that
  account's uni-vpn holds the status port, and off otherwise ([docs/mac-guard.md](docs/mac-guard.md)).
  It takes requests only from this Mac, never sets an address it is given, and removes itself
  10 minutes after the app went to the Trash.
- Windows: while connected, a network adapter "uni-vpn" exists, with an address but no
  gateway and no DNS. The service runs elevated as the signed-in user (Task Scheduler,
  "uni-vpn"), because Wintun needs administrator rights. For the same reason the program sits in
  `%ProgramFiles%\uni-vpn` and runs only its own programs and openconnect from Program Files, so nothing
  the user account can change runs elevated. Updates install without asking for a password.
- Updates: uni-vpn keeps itself up to date. A few times a day it asks GitHub whether there
  is a new version. If there is, it installs it while you are not on a university website.
  You notice nothing. To turn this off: open the app, click the gear, switch off "Automatic
  updates".
- Password and TOTP secret live in the GNOME keyring, the macOS keychain or the Windows
  Credential Manager, nowhere else. Setting up a university that is not listed asks its
  gateway for the login form once, without any user data. While connecting, openconnect reads the secret from a
  file readable only by the user, which is deleted immediately afterwards. The machine is
  therefore the second factor, the same way the KeePassXC token documented by the URZ is.
- macOS lists the service under System Settings, General, Login Items.

### Role models for the app

| Role model | Pattern taken |
|---|---|
| Mullvad VPN, Tailscale | main screen with one state, one button, settings behind a gear |
| Tailscale, macOS and Windows VPN settings | a problem in one sentence, its fix on a button below it (Update password, Repair), never a command |
| Tailscale (macOS) | menu bar icon that shows the state, menu with state, Connect/Disconnect, Settings…, Quit; Dock icon only while the window is open |
| Cisco Secure Client, Mullvad VPN (Windows) | notification area icon: left click opens the small fixed window, right click the menu; closing the window keeps the icon; Exit at the bottom |
| macOS System Settings | Account rows open their page, the back arrow returns; Cmd+, opens Settings |
| Google sign-in | one question per card, Next bottom right, Back bottom left, inline errors |
| Google Authenticator | the check code with a countdown ring |
| iOS and macOS Settings | grouped settings list, hints behind info icons |
| Mullvad VPN, Spotify | language follows the system, Settings, Language overrides it, each language in its own name |

### Development

`python3 -m unittest discover -s tests -t . -v` runs without a real VPN, against a fake
openconnect, on Linux, macOS and Windows. Design: `docs/superpowers/specs/2026-09-07-uni-vpn-design.md`,
other universities: `docs/superpowers/specs/2026-10-05-multi-university-design.md`. End-to-end tests:
`docs/e2e.md` (Linux), `docs/macos-test.md`, `docs/windows-test.md`.

Languages: English, German, French, Spanish, Chinese (Simplified and Traditional), one per
university language in the list. Every text the app, the menus and the service show lives in
`uni_vpn/locales/<code>.json`, `en.json` is the source; a new language is a copy of it plus an
entry in `uni_vpn/i18n.py` and `internal/i18n/i18n.go`; the Go core embeds the files. Service
messages are keys into it (`msg.<message_id>`): `status.json` carries them as `message_t`, API
errors as `error_t`.

## License

AGPL-3.0-or-later, Copyright (C) 2026 David Vinu.
