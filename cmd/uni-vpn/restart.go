package main

import "github.com/DavidVinu/uni-vpn/internal/updater"

// supervise is the restart on Windows (restart_daemon in uni_vpn/cli.py), here so that tests
// run on every system. Task Scheduler restarts nothing that ends normally, and the job object
// ends the children with this process, so this process stays as a small supervisor: it starts
// the program (run) until it ends with something other than "start me again". A program that
// already runs under a supervisor hands the restart back to it. A new version on trial
// (onTrial) that fails is started again, so that its starts count and it can go back to the
// previous version (updater.StartTrial).
func supervise(getenv func(string) string, environ []string, onTrial func() bool, run func(env []string) int) int {
	if getenv(updater.SupervisedEnv) != "" {
		return updater.RestartExit
	}
	env := append(append([]string(nil), environ...), updater.SupervisedEnv+"=1")
	retries := 0
	for {
		code := run(env)
		if code == updater.RestartExit {
			retries = 0 // another version: an update, or the previous one again
			continue
		}
		if code == 0 || retries > updater.TrialStarts || !onTrial() {
			return code
		}
		retries++
	}
}
