// Command uni-vpn is the Go core of uni-vpn. It serves the same local API as the Python
// service and reads the same config.toml and keyring entries.
//
// It implements what the service, the installers and the app need: daemon, update, setup,
// uninstall and app. The other commands of uni_vpn/cli.py run in the Python core while it is
// installed next to this one (fallback.go).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/coremain"
	"github.com/DavidVinu/uni-vpn/internal/credentials"
	"github.com/DavidVinu/uni-vpn/internal/daemon"
	"github.com/DavidVinu/uni-vpn/internal/desktop"
	"github.com/DavidVinu/uni-vpn/internal/guard"
	"github.com/DavidVinu/uni-vpn/internal/platform"
	"github.com/DavidVinu/uni-vpn/internal/service"
	"github.com/DavidVinu/uni-vpn/internal/updater"
	"github.com/DavidVinu/uni-vpn/internal/wintunnel"
)

// apiTokenEnv: when set, the local API answers only requests that carry this token.
const apiTokenEnv = "UNI_VPN_API_TOKEN"

// exitPortsTaken: the Android app's core found its port held by another app; the app says so
// (Core.kt) instead of waiting for it.
const exitPortsTaken = 3

const usage = "usage: uni-vpn [--config CONFIG] [--version] {daemon,update,setup,uninstall,app} ..."

func main() {
	// The hidden Ctrl+C helper of the Windows tunnel; returns for any other argv.
	wintunnel.RunCtrlCHelper(os.Args)
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	var args []string
	for _, a := range argv {
		if a != "" { // install.sh passes empty arguments under bash 3.2
			args = append(args, a)
		}
	}
	configPath, command, dryRun := "", "", false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--version":
			if slices.Contains(args, "--selftest") {
				selftest(configPath)
			}
			fmt.Println(versionLine())
			return 0
		case a == "-h" || a == "--help":
			fmt.Println(usage)
			return 0
		case a == "--config":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, usage+"\nuni-vpn: error: argument --config: expected one argument")
				return 2
			}
			i++
			configPath = args[i]
		case strings.HasPrefix(a, "--config="):
			configPath = strings.TrimPrefix(a, "--config=")
		case a == "--dry-run" && command == "update":
			dryRun = true
		case a == "--dry-run":
			fmt.Fprintf(os.Stderr, "%s\nuni-vpn: error: unrecognized arguments: %s\n", usage, a)
			return 2
		case command == "":
			command = a
			if run, ok := installCommands[command]; ok { // setup.go
				return run(configPath, args[i+1:])
			}
			if command == "guard" { // the Mac's guard of the proxy rule, as root
				return guard.Run(args[i+1:])
			}
		default:
			fmt.Fprintf(os.Stderr, "%s\nuni-vpn: error: unrecognized arguments: %s\n", usage, a)
			return 2
		}
	}
	switch command {
	case "daemon":
		return cmdDaemon(configPath)
	case "update":
		return cmdUpdate(dryRun)
	case "":
		fmt.Fprintln(os.Stderr, usage+"\nuni-vpn: error: the following arguments are required: command")
	default:
		if code, ok := runPython(argv); ok {
			return code
		}
		fmt.Fprintf(os.Stderr, "uni-vpn: '%s' is not available in the Go core yet, use the Python core\n", command)
	}
	return 2
}

func cmdDaemon(configArg string) int {
	exe := executable()
	harden()
	umask() // lock file, log and everything else readable only by the user
	normalPriority()
	// The Android app hands over its keys this way; openconnect and ocproxy need neither.
	apiToken := os.Getenv(apiTokenEnv)
	os.Unsetenv(apiTokenEnv)
	if platform.IsAndroid {
		credentials.AndroidStore()
		os.Unsetenv(credentials.KeyEnv)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	u := updater.New(daemon.Commit)
	ran := make(chan struct{})
	defer close(ran)
	var ready atomic.Bool
	err := coremain.Run(ctx, coremain.Options{ConfigArg: configArg, APIToken: apiToken,
		Trial: func() (string, bool) { return trial(u, time.Now(), crashFile()) },
		Started: func() {
			ready.Store(true)
			u.TrialReady(time.Now())
			select {
			case <-time.After(updater.TrialSettle):
				u.EndTrial()
				stopRecordingCrashes()
			case <-ran:
			}
		},
		Extend: func(log *slog.Logger, o *daemon.Options) {
			u.RemoveOld() // what the last update moved aside
			app := desktop.New(u.Root)
			if platform.IsMacOS {
				go app.UseUpdatedApp()
				if service.New().UpgradeProcessType() {
					log.Info("The service runs as an interactive job from the next login on, no longer throttled as a background one")
				}
			}
			// The Windows package has no scheduled task: Windows starts it at login.
			if platform.IsWindows && !platform.Packaged {
				go func() {
					if service.New().AddAccountTask() {
						log.Info("This account's service now starts from its own scheduled task")
					}
				}()
			}
			windows := &appWindows{restart: app.RestartApp, handOver: app.HandOverStaleCopy,
				updatedRunning: app.UpdatedAppRunning, log: log, wait: 4 * time.Second}
			o.Updater, o.AppPolled = u, windows.polled
			if apiToken != "" {
				// On a phone any app can listen on 127.0.0.1 before the core does: the app
				// talks to its core only while the ready file exists (docs/android.md).
				o.ReadyFile = platform.ReadyFile()
			}
		}})
	var logged *coremain.LoggedError
	switch {
	case err == nil:
		if ready.Load() {
			u.EndTrial() // stopped after it got ready: the version runs
		}
		return 0
	case errors.Is(err, coremain.ErrRestart):
		return restart(exe)
	case errors.Is(err, coremain.ErrLocked):
		fmt.Fprintln(os.Stderr, err)
		return 0
	case errors.Is(err, coremain.ErrPortsTaken):
		fmt.Fprintln(os.Stderr, err)
		return exitPortsTaken
	case errors.As(err, &logged):
		return 1
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}
