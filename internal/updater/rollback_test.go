package updater

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const commitC = "cccccccccccccccccccccccccccccccccccccccc"

// started is the updater of the program an update just put in place.
func (f *fixture) started(commit string) *Updater {
	return &Updater{Root: f.root, Commit: commit, GOOS: f.u.GOOS, GOARCH: f.u.GOARCH, Exe: f.u.Exe,
		Client: f.u.Client, Run: f.u.Run, Files: f.u.Files, Windows: f.u.Windows}
}

func (f *fixture) install() {
	f.t.Helper()
	if _, err := f.u.Check(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.u.Apply(); err != nil {
		f.t.Fatal(err)
	}
}

// startsUntilRollback starts the new version until it goes back, and returns how many starts
// that took.
func (f *fixture) startsUntilRollback(u *Updater, now time.Time) int {
	f.t.Helper()
	for i := 1; i <= 10; i++ {
		back, err := u.StartTrial(now.Add(time.Duration(i)*10*time.Second), time.Time{})
		if err != nil {
			f.t.Fatal(err)
		}
		if back != "" {
			if back != u.Commit {
				f.t.Fatal(back)
			}
			return i
		}
	}
	f.t.Fatal("never went back")
	return 0
}

// A release whose core answers --version but cannot run the service passes the smoke test and
// is installed. Its starts are counted, and after a few that never got the service running
// the previous core is back, and the old core does not install that version again.
func TestACoreThatDoesNotStartGoesBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'uni-vpn 0.1.2 " + commitB + "'; exit 0; fi\necho 'panic: config' >&2; exit 2\n"
	f := newFixture(t, makeZip(t, file{name: "bin/uni-vpn-core", body: script, mode: 0o755}))
	exe := filepath.Join(f.root, "bin", "uni-vpn-core")
	write(t, exe, "#!/bin/sh\necho old core works\n")
	os.Chmod(exe, 0o755)
	write(t, filepath.Join(f.root, CommitFile), commitA+"\n")
	f.u.Run = RunHidden
	f.install()
	if out, err := exec.Command(exe, "daemon").CombinedOutput(); err == nil {
		t.Fatalf("the new core started: %q", out)
	}
	trial, err := f.u.readTrial()
	if err != nil || trial.Commit != commitB || trial.Version != "0.1.2" || trial.Starts != 0 {
		t.Fatal(trial, err)
	}

	if n := f.startsUntilRollback(f.started(commitB), time.Now()); n != TrialStarts+1 {
		t.Fatal("went back after", n, "starts")
	}
	out, err := exec.Command(exe, "daemon").CombinedOutput()
	if err != nil || string(out) != "old core works\n" {
		t.Fatalf("after going back: %q %v", out, err)
	}
	if read(t, filepath.Join(f.root, CommitFile)) != commitA+"\n" || f.u.Skipped() != commitB {
		t.Fatal(read(t, filepath.Join(f.root, CommitFile)), f.u.Skipped())
	}
	for _, gone := range []string{filepath.Join(f.root, TrialFile), f.u.previous()} {
		if exists(gone) {
			t.Fatal("stayed:", gone)
		}
	}

	// The old core again: the same version is not installed again, a newer one is.
	if _, err := f.u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "did not start") || f.u.Pending() != "" {
		t.Fatal(err, f.u.Pending())
	}
	good := makeZip(t, file{name: "bin/uni-vpn-core", body: "#!/bin/sh\necho uni-vpn 0.1.3 " + commitC + "\n", mode: 0o755})
	name := ZipName("linux", "amd64")
	f.release.files[name] = good
	f.release.manifest = Manifest{Commit: commitC, Files: map[string]FileDigest{name: digest(good)}}
	if commit, err := f.u.Check(context.Background()); err != nil || commit != commitC {
		t.Fatal(commit, err)
	}
}

// Going back restores what the update replaced, removed and added, and the records.
func TestGoingBackRestoresEveryFile(t *testing.T) {
	f := newFixture(t, makeZip(t, file{name: "bin/uni-vpn-core", body: "new core", mode: 0o755},
		file{name: "app/linux/uni-vpn-app.py", body: "new window"}, file{name: "licenses/NEW", body: "added"}))
	write(t, filepath.Join(f.root, "app/linux/uni-vpn-app.py"), "old window")
	write(t, filepath.Join(f.root, "licenses/GONE"), "dropped by the update")
	write(t, filepath.Join(f.root, FilesList), "bin/uni-vpn-core\napp/linux/uni-vpn-app.py\nlicenses/GONE\n")
	write(t, filepath.Join(f.root, CommitFile), commitA+"\n")
	f.install()
	if exists(filepath.Join(f.root, "licenses/GONE")) || read(t, filepath.Join(f.root, "licenses/NEW")) != "added" {
		t.Fatal("the update did not install")
	}

	f.startsUntilRollback(f.started(commitB), time.Now())
	for rel, want := range map[string]string{"bin/uni-vpn-core": "old core", "app/linux/uni-vpn-app.py": "old window",
		"licenses/GONE": "dropped by the update", FilesList: "bin/uni-vpn-core\napp/linux/uni-vpn-app.py\nlicenses/GONE\n",
		CommitFile: commitA + "\n", "bin/uni-vpn": "python entry point"} {
		if got := read(t, filepath.Join(f.root, filepath.FromSlash(rel))); got != want {
			t.Fatalf("%s: %q", rel, got)
		}
	}
	if exists(filepath.Join(f.root, "licenses/NEW")) {
		t.Fatal("a file of the new version stayed")
	}
}

// On Windows the running program cannot be replaced: it goes aside as on an update.
func TestWindowsGoesBackPastTheRunningProgram(t *testing.T) {
	data := makeZip(t, file{name: "bin/uni-vpn-core.exe", body: "new core"})
	f := newFixture(t, data)
	name := ZipName("windows", "amd64")
	f.release.files[name] = data
	f.release.manifest = Manifest{Commit: commitB, Files: map[string]FileDigest{name: digest(data)}}
	f.u.GOOS, f.u.Exe, f.u.Windows = "windows", ExeName("windows"), true
	exe := filepath.Join(f.root, "bin", "uni-vpn-core.exe")
	write(t, exe, "old core")
	fsys := &winFS{busy: map[string]bool{exe: true}}
	f.u.Files = fsys
	f.install()
	// The new program runs and finds it has to go back; the old one ended.
	fsys.busy = map[string]bool{exe: true}
	f.startsUntilRollback(f.started(commitB), time.Now())
	if read(t, exe) != "old core" || read(t, exe+".old") != "new core" {
		t.Fatal(read(t, exe))
	}
	fsys.busy = map[string]bool{}
	f.u.RemoveOld()
	if exists(exe + ".old") {
		t.Fatal("the new program stayed aside")
	}
}

// A version that serves its ports ends the trial; the copy of the old one stays.
func TestAWorkingVersionEndsTheTrial(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	u := f.started(commitB)
	for i := 0; i < TrialStarts; i++ {
		if back, err := u.StartTrial(time.Now(), time.Time{}); back != "" || err != nil {
			t.Fatal(back, err)
		}
		// The old program's updater (another start) leaves another version's trial alone.
		f.u.EndTrial()
	}
	u.EndTrial()
	if exists(filepath.Join(f.root, TrialFile)) || !exists(filepath.Join(f.u.previous(), prevFiles, "bin", "uni-vpn-core")) {
		t.Fatal("trial still on, or the copy is gone")
	}
	for i := 0; i < 2*TrialStarts; i++ {
		if back, err := u.StartTrial(time.Now(), time.Time{}); back != "" || err != nil {
			t.Fatal(back, err)
		}
	}
	if read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "new core" {
		t.Fatal("went back")
	}
}

func TestTrialDecision(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		running string
		trial   trial
		back    bool
		left    *trial // the trial file afterwards, nil for none
	}{
		{"first start", commitB, trial{Commit: commitB, Since: now.Unix()}, false, &trial{Commit: commitB, Starts: 1, Since: now.Unix()}},
		{"third start", commitB, trial{Commit: commitB, Starts: 2, Since: now.Unix() - 60}, false, &trial{Commit: commitB, Starts: 3, Since: now.Unix() - 60}},
		{"fourth start", commitB, trial{Commit: commitB, Starts: 3, Since: now.Unix() - 60}, true, nil},
		{"many starts long ago", commitB, trial{Commit: commitB, Starts: 9, Since: now.Add(-TrialWindow - time.Minute).Unix()}, false, &trial{Commit: commitB, Starts: 1, Since: now.Unix()}},
		{"clock went back", commitB, trial{Commit: commitB, Starts: 3, Since: now.Add(time.Hour).Unix()}, false, &trial{Commit: commitB, Starts: 1, Since: now.Unix()}},
		{"another version runs", commitA, trial{Commit: commitB, Starts: 3, Since: now.Unix()}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, makeZip(t, coreZip...))
			f.install()
			u := f.started(tc.running)
			if err := u.writeTrial(&tc.trial); err != nil {
				t.Fatal(err)
			}
			back, err := u.StartTrial(now, time.Time{})
			if err != nil || (back != "") != tc.back {
				t.Fatal(back, err)
			}
			got, err := u.readTrial()
			if tc.left == nil && err == nil || tc.left != nil && (err != nil || *got != *tc.left) {
				t.Fatalf("trial afterwards: %+v %v", got, err)
			}
			if core := read(t, filepath.Join(f.root, "bin", "uni-vpn-core")); (core == "old core") != tc.back {
				t.Fatal(core)
			}
		})
	}
}

// Without a copy of the previous version there is nothing to go back to: the count stops.
func TestNoCopyNoRollback(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	os.RemoveAll(f.u.previous())
	u := f.started(commitB)
	if err := u.writeTrial(&trial{Commit: commitB, Starts: TrialStarts, Since: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	if back, err := u.StartTrial(time.Now(), time.Time{}); back != "" || err == nil {
		t.Fatal(back, err)
	}
	if exists(filepath.Join(f.root, TrialFile)) || read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "new core" {
		t.Fatal("still counting")
	}
}

// A copy that does not update itself never counts or goes back.
func TestTrialOnlyForAnInstallation(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	u := f.started(commitB)
	u.rootErr = "not an installation"
	if err := u.writeTrial(&trial{Commit: commitB, Starts: 9, Since: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	if back, err := u.StartTrial(time.Now(), time.Time{}); back != "" || err != nil {
		t.Fatal(back, err)
	}
	if read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "new core" {
		t.Fatal("went back")
	}
}

// An install that stopped halfway already replaced some files: the next try keeps the copy
// the first one made of them.
func TestASecondTryKeepsTheFirstCopy(t *testing.T) {
	f := newFixture(t, makeZip(t, file{name: "bin/uni-vpn-core", body: "new core", mode: 0o755},
		file{name: "licenses/LICENSE", body: "new license"}, file{name: "openconnect/openconnect", body: "new openconnect", mode: 0o755}))
	write(t, filepath.Join(f.root, "licenses/LICENSE"), "old license")
	write(t, filepath.Join(f.root, "openconnect/openconnect"), "old openconnect")
	fsys := &failFS{fail: "openconnect"}
	f.u.Files = fsys
	if _, err := f.u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.u.Apply(); err == nil {
		t.Fatal("the install did not fail")
	}
	fsys.fail = ""
	f.install()
	f.startsUntilRollback(f.started(commitB), time.Now())
	for rel, want := range map[string]string{"bin/uni-vpn-core": "old core", "licenses/LICENSE": "old license",
		"openconnect/openconnect": "old openconnect"} {
		if got := read(t, filepath.Join(f.root, filepath.FromSlash(rel))); got != want {
			t.Fatalf("%s: %q", rel, got)
		}
	}
}

// With automatic updates off, the package's version that went back is not copied again.
func TestAPackageVersionThatWentBackIsSkipped(t *testing.T) {
	f := newFixture(t, nil)
	dir := f.pkg("0.1.20", commitB, packageFiles...)
	write(t, filepath.Join(f.root, SkipFile), commitB+"\n")
	if commit, err := f.u.FromPackage(context.Background(), dir, "0.1.9"); commit != "" || err == nil {
		t.Fatal(commit, err)
	}
}

// A good release that got ready and was stopped (Repair, logout, a service restart, also by
// taskkill on Windows) four times within ten minutes stays: only starts that never got ready
// or crashed after it count.
func TestStopsAfterReadyDoNotCount(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	y := f.started(commitB)
	start := time.Now()
	for i := 0; i < 2*(TrialStarts+1); i++ {
		now := start.Add(time.Duration(i) * 40 * time.Second)
		if back, err := y.StartTrial(now, time.Time{}); back != "" || err != nil {
			t.Fatal(i, back, err)
		}
		y.TrialReady(now.Add(time.Second))
		// stopped after 30 s, before TrialSettle: EndTrial never ran
	}
	if read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "new core" || f.u.Skipped() != "" {
		t.Fatal("a good release went back")
	}
	if exists(filepath.Join(f.root, TrialFile)) {
		t.Fatal("trial still on")
	}
}

// A version that serves its ports and then crashes (sync, the first tick) still goes back.
func TestCrashesAfterReadyCount(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	y := f.started(commitB)
	start := time.Now()
	var crash time.Time
	for i := 1; i <= TrialStarts+1; i++ {
		now := start.Add(time.Duration(i) * 20 * time.Second)
		back, err := y.StartTrial(now, crash)
		if err != nil {
			t.Fatal(err)
		}
		if back != "" {
			if i != TrialStarts+1 || back != commitB {
				t.Fatal(i, back)
			}
			break
		}
		y.TrialReady(now.Add(time.Second))
		crash = now.Add(10 * time.Second)
	}
	if read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "old core" || f.u.Skipped() != commitB {
		t.Fatal("no rollback")
	}
}

// A run that got ready and then crashed counts; the next stop after ready ends the trial.
func TestTrialReadyDecision(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		trial trial
		crash time.Time
		left  *trial
	}{
		{"ready, stopped", trial{Commit: commitB, Starts: 3, Since: now.Unix() - 60, Ready: now.Unix() - 30}, time.Time{}, nil},
		{"ready, crash before it", trial{Commit: commitB, Starts: 3, Since: now.Unix() - 60, Ready: now.Unix() - 30}, now.Add(-40 * time.Second), nil},
		{"ready, crashed", trial{Commit: commitB, Starts: 2, Since: now.Unix() - 60, Ready: now.Unix() - 30}, now.Add(-30 * time.Second),
			&trial{Commit: commitB, Starts: 3, Since: now.Unix() - 60}},
		{"never ready", trial{Commit: commitB, Starts: 2, Since: now.Unix() - 60}, time.Time{}, &trial{Commit: commitB, Starts: 3, Since: now.Unix() - 60}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, makeZip(t, coreZip...))
			f.install()
			u := f.started(commitB)
			if err := u.writeTrial(&tc.trial); err != nil {
				t.Fatal(err)
			}
			if back, err := u.StartTrial(now, tc.crash); back != "" || err != nil {
				t.Fatal(back, err)
			}
			got, err := u.readTrial()
			if tc.left == nil && err == nil || tc.left != nil && (err != nil || *got != *tc.left) {
				t.Fatalf("trial afterwards: %+v %v", got, err)
			}
		})
	}
	// Ready is recorded only for a trial of the running version.
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	f.u.TrialReady(now)
	if got, err := f.u.readTrial(); err != nil || got.Ready != 0 {
		t.Fatal(got, err)
	}
	f.started(commitB).TrialReady(now)
	if got, err := f.u.readTrial(); err != nil || got.Ready != now.Unix() {
		t.Fatal(got, err)
	}
}

// A version prepared before another start went back from it is not installed: on Windows
// every account's daemon updates the same folder.
func TestAPendingUpdateThatWentBackIsNotInstalled(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	other := f.started(commitA)
	if c, err := other.Check(context.Background()); err != nil || c != commitB {
		t.Fatal(c, err)
	}
	f.install()
	f.startsUntilRollback(f.started(commitB), time.Now())
	if f.u.Skipped() != commitB || read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "old core" {
		t.Fatal("no rollback")
	}
	if _, err := other.Apply(); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatal("installed again:", err)
	}
	if read(t, filepath.Join(f.root, "bin", "uni-vpn-core")) != "old core" || exists(filepath.Join(f.root, TrialFile)) {
		t.Fatal("the skipped version is back")
	}
}

// An account that cannot write the installation does not take part in the trial, silently.
func TestATrialThisAccountCannotWriteIsLeftAlone(t *testing.T) {
	f := newFixture(t, makeZip(t, coreZip...))
	f.install()
	u := f.started(commitB)
	writeFile = func(name string, _ []byte, _ os.FileMode) error {
		return &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
	}
	defer func() { writeFile = os.WriteFile }()
	for i := 0; i < 2; i++ {
		if back, err := u.StartTrial(time.Now(), time.Time{}); back != "" || err != nil {
			t.Fatal(back, err)
		}
	}
	if got, err := u.readTrial(); err != nil || got.Starts != 0 {
		t.Fatal(got, err)
	}
}

// Going back removes the folders of an app the update added, not only its files.
func TestGoingBackRemovesAddedFolders(t *testing.T) {
	f := newFixture(t, makeZip(t, append(slices.Clone(coreZip),
		file{name: "desktop/Uni VPN.app/Contents/MacOS/Uni VPN", body: "app", mode: 0o755},
		file{name: "desktop/Uni VPN.app/Contents/Info.plist", body: "plist"})...))
	write(t, filepath.Join(f.root, "bin", "keep", "x"), "x")
	f.install()
	f.startsUntilRollback(f.started(commitB), time.Now())
	if exists(filepath.Join(f.root, "desktop")) {
		t.Fatal("hollow app left behind")
	}
	if !exists(filepath.Join(f.root, "bin", "keep", "x")) {
		t.Fatal("removed too much")
	}
}

func pkgOf(t *testing.T, commit, version string) string {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "bin/uni-vpn-core"), "#!/bin/sh\necho uni-vpn "+version+" "+commit+"\n")
	os.Chmod(filepath.Join(dir, "bin/uni-vpn-core"), 0o755)
	write(t, filepath.Join(dir, "ui/x.txt"), version)
	write(t, filepath.Join(dir, CommitFile), commit+"\n")
	return dir
}

func accountUpdater(root, commit, account string) *Updater {
	return &Updater{Root: root, Commit: commit, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Exe: ExeName(runtime.GOOS),
		Run: RunHidden, Files: osFS{}, Account: account}
}

// TB-1: two Windows accounts share the install. B's daemon (X) staged Y while its tunnel was
// in use; meanwhile A's daemon installed Y and then Z. B's stale Y is not installed over Z.
func TestAStalePendingUpdateDoesNotGoBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	const x, y, z = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222",
		"3333333333333333333333333333333333333333"
	root := filepath.Join(t.TempDir(), "uni-vpn")
	write(t, filepath.Join(root, "bin/uni-vpn-core"), "#!/bin/sh\necho uni-vpn 0.1.1 "+x+"\n")
	write(t, filepath.Join(root, "ui/x.txt"), "0.1.1")
	write(t, filepath.Join(root, CommitFile), x+"\n")
	ctx := context.Background()
	py, pz := pkgOf(t, y, "0.1.2"), pkgOf(t, z, "0.1.3")
	b := accountUpdater(root, x, "B")
	if c, err := b.FromPackage(ctx, py, "0.1.1"); c != y || err != nil {
		t.Fatal(c, err)
	}
	a := accountUpdater(root, x, "A")
	if c, err := a.FromPackage(ctx, py, "0.1.1"); c != y || err != nil {
		t.Fatal(c, err)
	}
	if _, err := a.Apply(); err != nil {
		t.Fatal(err)
	}
	a = accountUpdater(root, y, "A")
	a.StartTrial(time.Now(), time.Time{})
	a.EndTrial()
	if c, err := a.FromPackage(ctx, pz, "0.1.2"); c != z || err != nil {
		t.Fatal(c, err)
	}
	if _, err := a.Apply(); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Apply(); err == nil {
		t.Fatal("B installed", got)
	}
	commit, _ := os.ReadFile(filepath.Join(root, CommitFile))
	from, _ := os.ReadFile(filepath.Join(filepath.Dir(root), PreviousDir, prevFrom))
	if strings.TrimSpace(string(commit)) != z || strings.TrimSpace(string(from)) != y || !OnTrial(root) {
		t.Fatalf("disk %s, copy from %s", commit, from)
	}
	// B's next check finds Z, which is in place already: B restarts into it, and the copy and
	// the trial stay.
	if c, err := b.FromPackage(ctx, pz, "0.1.1"); c != z || err != nil {
		t.Fatal(c, err)
	}
	if got, err := b.Apply(); got != z || err != nil {
		t.Fatal(got, err)
	}
	from, _ = os.ReadFile(filepath.Join(filepath.Dir(root), PreviousDir, prevFrom))
	if tr, err := a.readTrial(); strings.TrimSpace(string(from)) != y || err != nil || tr.Commit != z {
		t.Fatalf("copy from %s, trial %+v %v", from, tr, err)
	}
}

// TB-2: accounts share the trial but not the crash file. A's run got ready and crashed; B's
// start does not end the trial, and A's crash counts.
func TestAnotherAccountsStartDoesNotEndTheTrial(t *testing.T) {
	root := filepath.Join(t.TempDir(), "uni-vpn")
	write(t, filepath.Join(root, "bin/uni-vpn-core"), "x")
	write(t, filepath.Join(root, TrialFile), `{"commit":"`+commitB+`","starts":0,"since":0}`)
	write(t, filepath.Join(filepath.Dir(root), PreviousDir, prevFrom), commitA)
	now := time.Now()
	a, b := accountUpdater(root, commitB, "A"), accountUpdater(root, commitB, "B")
	a.StartTrial(now, time.Time{})
	a.TrialReady(now.Add(time.Second))
	b.StartTrial(now.Add(25*time.Second), time.Time{})
	if !OnTrial(root) {
		t.Fatal("B's start ended A's trial")
	}
	a.StartTrial(now.Add(30*time.Second), now.Add(20*time.Second))
	tr, err := a.readTrial()
	if err != nil || tr.Starts != 3 {
		t.Fatal(tr, err)
	}
	// A run of its own that got ready and stopped without a crash still ends it.
	a.TrialReady(now.Add(31 * time.Second))
	a.StartTrial(now.Add(40*time.Second), now.Add(20*time.Second))
	if OnTrial(root) {
		t.Fatal("A's stop after ready did not end the trial")
	}
}
