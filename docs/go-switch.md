# Switching users from the Python core to the Go core

The Go core (`cmd/uni-vpn`, `internal/*`) serves the same local API as the Python service
(checked by `tests/contract`). This is how installed copies move over without anyone running a
command, and how the Go core updates itself afterwards.

## Files

The Go binary is `bin/uni-vpn-core` (`bin\uni-vpn-core.exe` on Windows), next to the helpers it
already looks for (`bin/uni-vpn-vpnc.js`, `bin/uni-vpn-ocproxy`). `bin/uni-vpn` stays the Python
entry point.

## Hand-over

`bin/uni-vpn` hands every command to `bin/uni-vpn-core` when that file exists next to it (and
`UNI_VPN_PYTHON` is not set): `os.execv` on Linux and macOS (same process id, so systemd and
launchd do not notice), a child process on Windows whose exit code it returns (the Python
supervisor in `cli.restart_daemon` keeps working: exit 75 still means "start me again").

So the service registrations written by Python setup (`python bin/uni-vpn daemon`) keep working
unchanged, and switching an installation over means putting one file in place. Removing it
switches back. Go setup registers the service with `bin/uni-vpn-core daemon` directly.

## Release files

CI builds (`packaging/build-core.sh`), on every push, one zip per platform holding the binary,
the app window and, on macOS and Windows, the installers' openconnect:

    uni-vpn-core-linux-amd64.zip     bin/uni-vpn-core, app/linux/uni-vpn-app.py
    uni-vpn-core-linux-arm64.zip     bin/uni-vpn-core, app/linux/uni-vpn-app.py
    uni-vpn-core-darwin-arm64.zip    bin/uni-vpn-core, desktop/Uni VPN.app, runtime/ (both processors)
    uni-vpn-core-darwin-amd64.zip    bin/uni-vpn-core, desktop/Uni VPN.app, runtime/ (both processors)
    uni-vpn-core-windows-amd64.zip   bin/uni-vpn-core.exe, desktop/ (Uni VPN.exe, WebView2), openconnect/
    uni-vpn-core-windows-arm64.zip   bin/uni-vpn-core.exe, desktop/, openconnect/ (the same x64 ones)

The two Mac zips are the same: core and app run on both processors, as the installer's do, so
that a Mac moved from Intel to Apple Silicon still starts the core it updated to
(`packaging/lipo` joins the two cores on Linux). uni-vpn-setup.exe holds both Windows cores and
installs the one for the processor; on ARM, openconnect and the app window are the x64 ones,
which Windows 11 emulates. On Windows openconnect/ replaces the installer's copy; on macOS
/Applications belongs to root, so runtime/ (openconnect and ocproxy with their libraries, one
folder per processor as in the .pkg) goes next to the core, and a copy of the .pkg's program
(`.package`) runs that one before the .pkg's (`internal/platform`). The updates replace these
files but never delete them, so a release without them leaves the installed openconnect. On
Linux openconnect comes from the distribution.

## The app window after an update

On Linux and Windows the update replaces the app window's files where the app entries point.
On macOS /Applications belongs to root, so the update puts the app next to the core
(`<root>/desktop/Uni VPN.app`); from then on the login item and `uni-vpn app` start that one
(`internal/desktop`), and the copy in /Applications stays the Launchpad entry.

The app windows restart themselves: when their program file changed (the same new file in two
status polls in a row) and their window is closed, they start the new version without a window
(`--hidden --after <pid>`, the new one waits for the old one to quit) and quit (on Linux the new
version takes the old one's process instead, exec, so that it stays in the systemd unit it ran
in); on macOS also when the copy in /Applications sees the updated one. They say so with
`shell=1` in their status
request (`status.json?menu=...&shell=1`). An app window of an earlier version, which asks
without it, is switched by the service: once the updates have installed the app, it ends it and
starts the new one without a window (`desktop.RestartApp`; on Linux in the desktop session of the
old one, read from /proc). The service does that once per start, and never when the user removed
the app's login item. A window the user opens later from an old copy while the updated one runs
(on macOS the one in /Applications, through Launchpad, Spotlight or a uni-vpn:// link) is handed
over instead (`desktop.HandOverStaleCopy`): only that copy ends (`pkill -U <uid> -f` on its own
program) and the updated app shows its window (`open -a`). The updated one counts as running when
it asked for the status in the last 8 s or, on macOS, when its process runs (`pgrep -U <uid> -f`
on its program; App Nap can slow its polls); then the service never restarts it.

Next to them, `core-manifest.json`:

    {"commit": "<40 hex>", "handover": false,
     "files": {"uni-vpn-core-linux-amd64.zip": {"sha256": "<64 hex>", "size": 123}, ...}}

The binary carries its commit:
`go build -ldflags "-X github.com/DavidVinu/uni-vpn/internal/daemon.Commit=<sha>" ./cmd/uni-vpn`.
`uni-vpn-core --version` then prints `uni-vpn <version> <commit>` (just `uni-vpn <version>`
without one), and the status reports it as `commit`. From main they are uploaded to the release "latest" next to the
installers, after the commit was promoted to "stable":
`https://github.com/DavidVinu/uni-vpn/releases/latest/download/core-manifest.json`.

`handover` is true when the tracked file `packaging/handover` exists. It is the switch.

## The Python updater

Unchanged while `handover` is false. When it finds a new stable commit and the manifest names the
same commit, says `handover: true` and has a zip for this platform, it downloads that zip as well,
checks size and SHA-256, runs `<staged>/bin/uni-vpn-core --version` (must print the commit), and
installs it together with the source files. The restart that follows starts the Go core through
the hand-over.

## The Go updater

`internal/updater`, run by the daemon (`internal/daemon/update.go`). Same schedule and the same
rules as the Python one (first check after 10 minutes, then every 5 hours plus up to 30 minutes,
switching `auto_update` on checks right away, applied only when idle, `auto_update` in
config.toml, `update_pending` in status). It reads the manifest, compares the commit with its
own, downloads the zip for its platform (size limit, then size and SHA-256 from the manifest),
unpacks it into `.uni-vpn-core-update-*` next to the install root (paths outside the root,
absolute paths, `..` and symlinks are refused), runs `<staged>/bin/uni-vpn-core --version`
(must print the manifest's commit) and replaces the files one by one. On Windows a file that is
in use (the running .exe) is renamed to `<name>.old` first (`<name>.1.old` and so on while an
older `.old` is still running) and removed on the next start.

With `auto_update` off, a Linux copy made from a .deb or .rpm (`.package`) takes the version of
the package's app folder instead, when the user installed a newer one (`FromPackage`: the
package's `.commit`, its program's version `0.1.<run>` past this one's, copied and tested the
same way). The package watcher looks again as soon as the package's `.commit` changes.

The install root is the folder above `bin/` holding the running `uni-vpn-core`. The updater
records the files it installed in `<root>/.core-files` and the commit in `<root>/.commit`. It
only ever deletes files listed there, so the Python tree stays for the hand-over chain. A build
without a commit (a developer's `go build`), a binary outside `bin/` of an installation and a
root with `.git` never update themselves.

`uni-vpn-core update` checks right away, installs what it finds and restarts the service
(`--dry-run` only says what it would do).

The smoke test is `<staged>/bin/uni-vpn-core --version --selftest`: a version that knows
`--selftest` reads config.toml (read only) before it prints the version line, an older one
ignores it.

Going back (`internal/updater/rollback.go`), one generation. Before replacing anything the
install copies every file it replaces or removes into `.uni-vpn-core-previous/files/` next to the
install root, with the old `.core-files` and `.commit` and the list of files it adds, and writes
`<root>/.update-trial` (new commit and version, start count, time). The `daemon` command counts
each start right after it takes the lock, before the log, config.toml, sync and the ports (a
second core that finds the lock held does not count). Once the daemon is ready (its ports are
open, or it found the status port held by another account) it writes the time to the trial file,
and a minute later it deletes the trial file; the copy stays until the next update. A run that
got ready and then ended without a crash (SIGTERM, Repair, logout, also taskkill on Windows) ends
the trial too: at its clean exit, or at the next start. While a version is on trial the daemon
writes crash reports to `crash.log` next to its log; a run that crashed after it got ready
counts. A standard Windows account, which cannot write Program Files, does not take part. A trial
file of another commit is deleted (an install that stopped before the program, or an
installer's). On the 4th failed start within 10 minutes the core puts the copy back (the program
last; on Windows the running .exe goes to `.old` as in an update), removes the added files,
writes the commit to `<root>/.update-skip`, logs it and restarts into the previous version (exec,
or exit 75 to the Windows supervisor). Check and FromPackage refuse that commit; the next one is
installed as usual. The Windows supervisor starts a new version on trial that fails again (at
most 5 times for each version) so that it can count its starts. A pending update of a commit that
went back in the meantime is not installed. Going back also removes the folders the added files
leave empty, and on macOS the old core points a login item on the removed app back at the .pkg's
app. There is nothing to go back to when the previous version was installed by an updater without
this (then the count just stops), and the guard on macOS is not part of the updates. The Windows
package (MSIX) never updates itself, and the .deb/.rpm only through the user's copy
(`uni-vpn-open`), which this covers. Uninstalling removes the copy (setup, `[UninstallDelete]`).

Restart after an update: `syscall.Exec` of the new binary with the same arguments on Linux and
macOS; on Windows exit 75 when `UNI_VPN_SUPERVISED` is set, otherwise stay as a supervisor that
starts the new binary until it exits with something other than 75.

## Order

1. Ship hand-over code in Python, Go updater, Go setup, and the release files with
   `handover: false`. Users stay on Python and pick up the hand-over code.
2. CI tests the switch end to end on Linux, macOS and Windows runners: a Python install, the
   Python updater against the new manifest, then the status page answered by the Go core.
3. Add `packaging/handover`. Users move to Go with their next automatic update.
4. Installers ship the Go core without Python (`packaging/stage-app.sh --go`): the .pkg,
   uni-vpn-setup.exe and the .deb/.rpm (amd64, and uni-vpn-arm64.deb/.rpm) hold
   `bin/uni-vpn-core`, its helpers and the app windows, no `uni_vpn/` and no install scripts.
   `uni-vpn-open` (macOS, Linux) and the Windows setup run `uni-vpn-core setup`; uninstalling
   on Windows runs `uni-vpn-core uninstall --yes`. `uni-vpn-open` replaces a user's copy of the
   Python program with the Go core, the Windows setup deletes Python and the Python program
   from its folder, and the removal watchers of both cores count a package with either the
   Python program or the Go core as still installed.
