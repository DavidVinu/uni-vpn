package updater

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// One generation of rollback (docs/go-switch.md): install keeps the files it replaces in
// PreviousDir and writes TrialFile. A start of the daemon counts as failed in TrialFile when
// it never got ready (served its ports) or crashed soon after; a run that got ready and was
// stopped (a signal, Repair, logout) ends the trial. A version that keeps failing is replaced
// by the previous version again, and its commit is not installed again.
const (
	// PreviousDir, next to the install root, holds the files the last update replaced.
	PreviousDir = ".uni-vpn-core-previous"
	// TrialFile, in the root: the version the last update installed, until it ran.
	TrialFile = ".update-trial"
	// SkipFile, in the root: the commit that went back, not installed again.
	SkipFile = ".update-skip"
	// TrialStarts is how many starts a new version gets before it goes back.
	TrialStarts = 3
	// TrialWindow: the starts count within this time of the first one.
	TrialWindow = 10 * time.Minute
	// TrialSettle is how long the daemon must run after it got ready before the trial ends:
	// what it starts right after (sync, the first tick) may still crash it.
	TrialSettle = time.Minute
)

// Within PreviousDir.
const (
	prevFiles  = "files"      // the replaced files, by their path below the root
	prevAdded  = "added"      // files the update added, one per line
	prevList   = "core-files" // the root's .core-files before the update
	prevCommit = "commit"     // the root's .commit before the update
	prevFrom   = "from"       // the commit of the program that made the copy
)

type trial struct {
	Commit  string `json:"commit"`
	Version string `json:"version,omitempty"`
	Starts  int    `json:"starts"`
	Since   int64  `json:"since"` // Unix seconds of the first counted start
	// Ready is when the last counted start got ready (Unix seconds), 0 before.
	Ready int64 `json:"ready,omitempty"`
	// ReadyBy is the account whose start got ready: only its crash file tells a crash.
	ReadyBy string `json:"ready_by,omitempty"`
}

func (u *Updater) previous() string { return filepath.Join(filepath.Dir(u.Root), PreviousDir) }

func (u *Updater) readTrial() (*trial, error) {
	data, err := os.ReadFile(filepath.Join(u.Root, TrialFile))
	if err != nil {
		return nil, err
	}
	var t trial
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// writeFile is os.WriteFile; tests refuse it as Program Files does a standard account.
var writeFile = os.WriteFile

func (u *Updater) writeTrial(t *trial) error {
	data, _ := json.Marshal(t)
	path := filepath.Join(u.Root, TrialFile)
	if err := writeFile(path+".tmp", data, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Skipped is the commit that did not start and went back, "" for none.
func (u *Updater) Skipped() string {
	data, _ := os.ReadFile(filepath.Join(u.Root, SkipFile))
	return strings.TrimSpace(string(data))
}

func skippedError(commit string) error {
	return errorf("the version %s did not start on this computer, waiting for a newer one", commit[:7])
}

// savePrevious copies the files install is about to replace or remove into PreviousDir.
// A copy the running program made already (an install that stopped halfway) is kept and
// only completed: the files the first try replaced are no longer the old ones.
func (u *Updater) savePrevious(s *staged, listed []string) error {
	dir := u.previous()
	data, _ := os.ReadFile(filepath.Join(dir, prevFrom))
	keep := u.Commit != "" && strings.TrimSpace(string(data)) == u.Commit
	if !keep {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for name, src := range map[string]string{prevList: FilesList, prevCommit: CommitFile} {
			data, err := os.ReadFile(filepath.Join(u.Root, src))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
			}
			if err != nil {
				return err
			}
		}
	}
	added := readLines(filepath.Join(dir, prevAdded))
	saved := func(rel string) bool {
		return exists(filepath.Join(dir, prevFiles, filepath.FromSlash(rel))) ||
			slices.ContainsFunc(added, func(a string) bool { return fold(a) == fold(rel) })
	}
	for _, rel := range union(listed, s.files) {
		if saved(rel) {
			continue
		}
		inNew := slices.ContainsFunc(s.files, func(f string) bool { return fold(f) == fold(rel) })
		st, err := os.Lstat(u.path(rel))
		if errors.Is(err, fs.ErrNotExist) {
			if inNew {
				added = append(added, rel)
			}
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || (inNew && same(filepath.Join(s.folder, filepath.FromSlash(rel)), u.path(rel))) ||
			(!inNew && installersOwn(rel)) {
			continue
		}
		in, err := os.Open(u.path(rel))
		if err != nil {
			return err
		}
		err = place(in, filepath.Join(dir, prevFiles, filepath.FromSlash(rel)), rel, st.Mode())
		in.Close()
		if err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, prevAdded), []byte(strings.Join(added, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	// Last: a copy without it is incomplete and made again.
	return os.WriteFile(filepath.Join(dir, prevFrom), []byte(u.Commit+"\n"), 0o644)
}

func readLines(path string) []string {
	data, _ := os.ReadFile(path)
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && CheckPath(line) == nil {
			out = append(out, line)
		}
	}
	return out
}

// StartTrial counts a start of the daemon while the version the last update installed is
// on trial. A run before that got ready and did not crash since (lastCrash, when this
// account's daemon last wrote a crash report, zero for never) was stopped: the version runs
// and the trial ends. After more than TrialStarts failed starts within TrialWindow it puts
// the previous version back and returns its commit: the caller then starts the program
// again. Call it first thing in the daemon, after the lock and before anything that could
// fail. An account that cannot write the root (a standard account on Windows) does not take
// part.
func (u *Updater) StartTrial(now, lastCrash time.Time) (rolledBack string, err error) {
	if u.Disabled() != "" {
		return "", nil
	}
	t, err := u.readTrial()
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil || t.Commit != u.Commit {
		// Another version is in place: an install that stopped before the program, or an
		// installer's.
		os.Remove(filepath.Join(u.Root, TrialFile))
		return "", nil
	}
	if t.Ready != 0 && t.ReadyBy == u.Account && lastCrash.Unix() < t.Ready {
		os.Remove(filepath.Join(u.Root, TrialFile))
		return "", nil
	}
	// Another account's run got ready: whether it crashed is in its crash file, so this start
	// counts.
	t.Ready, t.ReadyBy = 0, ""
	if since := time.Unix(t.Since, 0); now.Before(since) || now.Sub(since) > TrialWindow {
		t.Starts, t.Since = 0, now.Unix()
	}
	t.Starts++
	if t.Starts <= TrialStarts {
		if err := u.writeTrial(t); err != nil && !errors.Is(err, fs.ErrPermission) {
			return "", err
		}
		return "", nil
	}
	if err := u.rollback(t.Commit); errors.Is(err, errNotOurs) {
		return "", nil
	} else if err != nil {
		return "", errorf("going back to the previous version failed: %s", err)
	}
	return t.Commit, nil
}

// OnTrial reports whether a version the last update installed in root is on trial.
func OnTrial(root string) bool { return exists(filepath.Join(root, TrialFile)) }

// TrialReady records that this start of the version on trial got ready: when it is stopped
// before the trial ends without a crash, the next start ends the trial (StartTrial).
func (u *Updater) TrialReady(now time.Time) {
	if u.Disabled() != "" {
		return
	}
	if t, err := u.readTrial(); err == nil && t.Commit == u.Commit {
		t.Ready, t.ReadyBy = now.Unix(), u.Account
		_ = u.writeTrial(t)
	}
}

// EndTrial: the version on trial runs. The copy of the previous one stays until the next
// update.
func (u *Updater) EndTrial() {
	if u.Disabled() != "" {
		return
	}
	if t, err := u.readTrial(); err == nil && t.Commit == u.Commit {
		os.Remove(filepath.Join(u.Root, TrialFile))
	}
}

// errNotOurs: this account cannot change the installation, nothing changed.
var errNotOurs = errors.New("the installation cannot be changed from this account")

// rollback puts PreviousDir back in place of the version bad. It can run again after it
// stopped halfway: the trial file goes last.
func (u *Updater) rollback(bad string) error {
	dir := u.previous()
	if !exists(filepath.Join(dir, prevFrom)) {
		// Nothing to go back to: stop counting.
		os.Remove(filepath.Join(u.Root, TrialFile))
		return errors.New("no copy of the previous version")
	}
	if err := os.WriteFile(filepath.Join(u.Root, SkipFile), []byte(bad+"\n"), 0o644); errors.Is(err, fs.ErrPermission) {
		return errNotOurs
	} else if err != nil {
		return err
	}
	var files []string
	root := filepath.Join(dir, prevFiles)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == root {
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return err
	}
	// The program last, as in install.
	isExe := func(rel string) bool { return fold(rel) == fold(u.Exe) }
	for _, rel := range slices.DeleteFunc(slices.Clone(files), isExe) {
		if err := u.replace(filepath.Join(root, filepath.FromSlash(rel)), u.path(rel)); err != nil {
			return err
		}
	}
	for _, rel := range readLines(filepath.Join(dir, prevAdded)) {
		if st, err := os.Lstat(u.path(rel)); err == nil && st.Mode().IsRegular() && !isExe(rel) {
			_ = u.Files.Remove(u.path(rel))
			u.removeEmptyDirs(rel)
		}
	}
	for name, dest := range map[string]string{prevList: FilesList, prevCommit: CommitFile} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			os.Remove(filepath.Join(u.Root, dest))
			continue
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(u.Root, dest), data, 0o644)
		}
		if err != nil {
			return err
		}
	}
	if slices.ContainsFunc(files, isExe) {
		if err := u.replace(filepath.Join(root, filepath.FromSlash(u.Exe)), u.path(u.Exe)); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(u.Root, TrialFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	os.RemoveAll(dir)
	return nil
}

// removeEmptyDirs removes the folders of rel below the root that are empty now: an app the
// update added leaves no hollow bundle behind.
func (u *Updater) removeEmptyDirs(rel string) {
	for dir := filepath.Dir(u.path(rel)); dir != u.Root && strings.HasPrefix(dir, u.Root+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			return
		}
	}
}
