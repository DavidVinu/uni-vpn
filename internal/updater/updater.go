// Package updater is the self-updater of the Go core. It mirrors uni_vpn/updater.py, but
// installs the release files of docs/go-switch.md (core-manifest.json and one zip per
// platform) instead of the source archive.
//
// The URLs are constants: on Windows the service runs elevated and writes to Program Files,
// so nothing the user can change may decide which files it installs.
package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/platform"
)

const (
	ManifestURL = "https://github.com/DavidVinu/uni-vpn/releases/latest/download/core-manifest.json"
	// DownloadURL is where the zips named in the manifest are.
	DownloadURL = "https://github.com/DavidVinu/uni-vpn/releases/latest/download/"
	CommitFile  = ".commit"
	// FilesList records the files the Go updater installed, one relative path per line.
	FilesList = ".core-files"
	// RestartExit is the exit code of a daemon that updated itself and wants to be started
	// again (EX_TEMPFAIL), the same as the Python core's.
	RestartExit   = 75
	SupervisedEnv = "UNI_VPN_SUPERVISED"

	maxManifest = 1 << 20
	maxDownload = 256 << 20
	maxUnpacked = 512 << 20
	// StagePrefix names the folder a new version is unpacked into, next to the install root.
	StagePrefix = ".uni-vpn-core-update-"
)

var (
	commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidCommit reports whether s is a full commit id.
func ValidCommit(s string) bool { return commitRe.MatchString(s) }

// Error is an update problem in plain words; the service logs it and tries again later.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Runner runs a program with a time limit and returns what it printed.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// RunHidden is the real Runner: no console window on Windows.
func RunHidden(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	platform.HideWindow(cmd)
	cmd.WaitDelay = 5 * time.Second
	return cmd.CombinedOutput()
}

// FS is what install does with files. On Windows a running program can be renamed but not
// replaced or deleted; tests imitate that on any system.
type FS interface {
	Rename(oldpath, newpath string) error
	Remove(name string) error
}

type osFS struct{}

func (osFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (osFS) Remove(name string) error             { return os.Remove(name) }

// Updater checks for and installs new versions of the files under Root.
type Updater struct {
	// Root is the install root: the parent of bin/, which holds the running program.
	Root string
	// Commit is the commit the running program was built from, "" for a developer build.
	Commit string
	GOOS   string
	GOARCH string
	Client *http.Client
	Run    Runner
	Files  FS
	// Windows moves a file that is in use out of the way before replacing it.
	Windows bool
	// Exe is the program's own path below Root, slash-separated.
	Exe string
	// Account is who runs it (a user id, on Windows a SID): on Windows every account's daemon
	// shares the install and its trial, but not its crash file.
	Account string
	// rootErr is why Root is not an installation the updater may change.
	rootErr string

	mu      sync.Mutex
	pending string
	staged  *staged
}

// ExeName is the Go core's file name below the install root.
func ExeName(goos string) string {
	if goos == "windows" {
		return "bin/uni-vpn-core.exe"
	}
	return "bin/uni-vpn-core"
}

// New updates the installation the running program is part of.
func New(commit string) *Updater {
	u := &Updater{Commit: commit, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Client: http.DefaultClient,
		Run: RunHidden, Files: osFS{}, Windows: runtime.GOOS == "windows", Exe: ExeName(runtime.GOOS)}
	if me, err := user.Current(); err == nil {
		u.Account = me.Uid
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		u.rootErr = "the program cannot find its own folder"
		return u
	}
	u.Root, u.rootErr = rootOf(exe, u.Exe)
	return u
}

// rootOf is the install root of the program at exe: the parent of its bin folder. Only
// bin/uni-vpn-core of an installation counts; for a copy anywhere else (say /usr/local/bin)
// the root would be a folder the updater has no business writing to.
func rootOf(exe, name string) (root, problem string) {
	root = filepath.Dir(filepath.Dir(exe))
	if !strings.EqualFold(filepath.Join(root, filepath.FromSlash(name)), exe) {
		return root, "the program is not in the bin folder of an installation"
	}
	return root, ""
}

// Installed is the commit the running program was built from, "" when unknown.
func (u *Updater) Installed() string { return u.Commit }

// Pending is the commit that is downloaded and ready to install, "" when there is none.
func (u *Updater) Pending() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.pending
}

// Disabled says why this copy never updates itself, "" when it does.
func (u *Updater) Disabled() string {
	switch {
	case runtime.GOOS == "android":
		return "the app store updates the Android app"
	case runtime.GOOS == "ios":
		return "the App Store updates the iPhone app"
	case !ValidCommit(u.Commit):
		return "this copy was built without a version number"
	case u.rootErr != "":
		return u.rootErr
	case exists(filepath.Join(u.Root, ".git")):
		return "this copy is a git checkout, update it with git pull"
	}
	return ""
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Manifest is core-manifest.json.
type Manifest struct {
	Commit   string                `json:"commit"`
	Handover bool                  `json:"handover"`
	Files    map[string]FileDigest `json:"files"`
}

type FileDigest struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// ZipName is the release file for a platform.
func ZipName(goos, goarch string) string { return fmt.Sprintf("uni-vpn-core-%s-%s.zip", goos, goarch) }

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "uni-vpn")
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, errors.New("the file is larger than expected")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("the file is larger than expected")
	}
	return data, nil
}

// LatestManifest fetches and checks core-manifest.json.
func (u *Updater) LatestManifest(ctx context.Context) (*Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := u.get(ctx, ManifestURL, maxManifest)
	if err != nil {
		return nil, errorf("checking for updates failed: %s", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, errorf("unexpected answer when checking for updates: %s", err)
	}
	if !ValidCommit(m.Commit) {
		return nil, errorf("unexpected answer when checking for updates: no valid version number")
	}
	for name, f := range m.Files {
		if !sha256Re.MatchString(f.SHA256) || f.Size <= 0 || f.Size > maxDownload {
			return nil, errorf("unexpected answer when checking for updates: bad entry for %s", name)
		}
	}
	return &m, nil
}

// Check downloads, unpacks and tests the newest version. It returns its commit, ready for
// Apply, or "" when this one is current or this copy does not update itself.
func (u *Updater) Check(ctx context.Context) (string, error) {
	if p := u.Pending(); p != "" {
		return p, nil
	}
	if u.Disabled() != "" {
		return "", nil
	}
	m, err := u.LatestManifest(ctx)
	if err != nil {
		return "", err
	}
	if m.Commit == u.Commit {
		return "", nil
	}
	if m.Commit == u.Skipped() {
		return "", skippedError(m.Commit)
	}
	name := ZipName(u.GOOS, u.GOARCH)
	digest, ok := m.Files[name]
	if !ok {
		return "", errorf("there is no update for this computer (%s/%s)", u.GOOS, u.GOARCH)
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	data, err := u.get(dctx, DownloadURL+name, digest.Size)
	if err != nil {
		return "", errorf("downloading the update failed: %s", err)
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != digest.Size || hex.EncodeToString(sum[:]) != digest.SHA256 {
		return "", errorf("the download is damaged, try again")
	}
	s, err := u.stage(data, m.Commit)
	if err != nil {
		return "", err
	}
	if err := u.smokeTest(ctx, s); err != nil {
		s.discard()
		return "", err
	}
	u.mu.Lock()
	u.pending, u.staged = m.Commit, s
	u.mu.Unlock()
	return m.Commit, nil
}

// staged is a new version unpacked next to the program, not yet in place.
type staged struct {
	folder  string
	files   []string // slash-separated, relative to the root
	commit  string
	version string // as the program says it, "" when it did not
}

func (s *staged) discard() { os.RemoveAll(s.folder) }

// CheckPath accepts a slash-separated relative path that stays inside the root.
func CheckPath(name string) error {
	bad := name == "" || strings.ContainsAny(name, "\\:\x00") || strings.HasPrefix(name, "/")
	for _, part := range strings.Split(name, "/") {
		bad = bad || part == "" || part == "." || part == ".."
	}
	if bad {
		return fmt.Errorf("unexpected path in the download: %q", name)
	}
	return nil
}

// fold compares paths the way case-insensitive file systems do (macOS, Windows).
func fold(name string) string { return strings.ToLower(name) }

// stage unpacks the zip into a new folder next to the root (same file system, so installing
// is a rename). Nothing under the root changes.
func (u *Updater) stage(data []byte, commit string) (*staged, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errorf("the download is damaged, try again (%s)", err)
	}
	var entries []*zip.File
	seen := map[string]bool{}
	var total uint64
	for _, f := range archive.File {
		name := strings.TrimSuffix(f.Name, "/")
		if err := CheckPath(name); err != nil {
			return nil, &Error{err.Error()}
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() {
			return nil, errorf("unexpected file in the download: %q", name)
		}
		if seen[fold(name)] {
			return nil, errorf("unexpected path in the download: %q appears twice", name)
		}
		seen[fold(name)] = true
		total += f.UncompressedSize64
		if total > maxUnpacked {
			return nil, errorf("the download is larger than expected")
		}
		entries = append(entries, f)
	}
	if !seen[fold(u.Exe)] {
		return nil, errorf("the download does not look like uni-vpn")
	}
	folder, err := os.MkdirTemp(filepath.Dir(u.Root), StagePrefix)
	if err != nil {
		return nil, errorf("unpacking the update failed: %s", err)
	}
	s := &staged{folder: folder, commit: commit}
	for _, f := range entries {
		if err := unpack(f, filepath.Join(folder, filepath.FromSlash(f.Name))); err != nil {
			s.discard()
			if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, errorf("the download is damaged, try again (%s)", err)
			}
			return nil, errorf("unpacking the update failed: %s", err)
		}
		s.files = append(s.files, f.Name)
	}
	return s, nil
}

// syncFile is (*os.File).Sync; tests count the calls.
var syncFile = (*os.File).Sync

func unpack(f *zip.File, dest string) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	// The archive's own size is checked by archive/zip while reading, like the checksum.
	return place(io.LimitReader(r, int64(f.UncompressedSize64)+1), dest, f.Name, f.Mode())
}

// place writes the staged file dest, name below the root, from r; mode is the original's.
func place(r io.Reader, dest, name string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	if err == nil {
		// On disk before install renames it into place: after a power cut the program must
		// not be an empty file (macOS and Windows do not order the rename after the data).
		err = syncFile(out)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o644)
	if strings.HasPrefix(name, "bin/") || mode.Perm()&0o111 != 0 {
		perm = 0o755
	}
	// Explicitly: the service runs with umask 077.
	return os.Chmod(dest, perm)
}

// FromPackage prepares the version in dir, the app folder of the .deb or .rpm this copy came
// from (packaging/uni-vpn-open), when it is newer than this one, version: with automatic
// updates off nothing else brings a version the user installed. It returns its commit, ready
// for Apply, or "" when the package has none newer.
func (u *Updater) FromPackage(ctx context.Context, dir, version string) (string, error) {
	if p := u.Pending(); p != "" {
		return p, nil
	}
	if u.Disabled() != "" {
		return "", nil
	}
	data, err := os.ReadFile(filepath.Join(dir, CommitFile))
	commit := strings.TrimSpace(string(data))
	if err != nil || !ValidCommit(commit) || commit == u.Commit {
		return "", nil
	}
	if commit == u.Skipped() {
		return "", skippedError(commit)
	}
	vctx, cancel := context.WithTimeout(ctx, time.Minute)
	out, err := u.Run(vctx, filepath.Join(dir, filepath.FromSlash(u.Exe)), "--version")
	cancel()
	// "uni-vpn 0.1.<CI run> <commit>"
	if fields := strings.Fields(string(out)); err != nil || len(fields) < 2 || !Newer(fields[1], version) {
		return "", nil
	}
	s, err := u.stageFrom(dir, commit)
	if err != nil {
		return "", err
	}
	if err := u.smokeTest(ctx, s); err != nil {
		s.discard()
		return "", err
	}
	u.mu.Lock()
	u.pending, u.staged = commit, s
	u.mu.Unlock()
	return commit, nil
}

// stageFrom copies the package's folder dir into a new folder next to the root, as stage
// unpacks a download, without its records.
func (u *Updater) stageFrom(dir, commit string) (*staged, error) {
	folder, err := os.MkdirTemp(filepath.Dir(u.Root), StagePrefix)
	if err != nil {
		return nil, errorf("copying the update failed: %s", err)
	}
	s := &staged{folder: folder, commit: commit}
	var total int64
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == CommitFile || name == FilesList || name == platform.PackageMarker {
			return nil
		}
		if err := CheckPath(name); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected file in the package: %q", name)
		}
		if total += info.Size(); total > maxUnpacked {
			return errors.New("the package is larger than expected")
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := place(in, filepath.Join(folder, filepath.FromSlash(name)), name, info.Mode()); err != nil {
			return err
		}
		s.files = append(s.files, name)
		return nil
	})
	if err == nil && !slices.ContainsFunc(s.files, func(f string) bool { return fold(f) == fold(u.Exe) }) {
		err = errors.New("the package does not look like uni-vpn")
	}
	if err != nil {
		s.discard()
		return nil, errorf("copying the update failed: %s", err)
	}
	return s, nil
}

// Newer reports whether version a, numbers with dots (0.1.<CI run>), is past b.
func Newer(a, b string) bool {
	parse := func(v string) []int {
		var numbers []int
		for _, part := range strings.Split(v, ".") {
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || part[0] == '+' {
				return nil
			}
			numbers = append(numbers, n)
		}
		return numbers
	}
	x, y := parse(a), parse(b)
	return x != nil && y != nil && slices.Compare(x, y) > 0
}

// smokeTest: the new program must start and know its commit. With --selftest it also reads
// config.toml first (cmd/uni-vpn); a version without it ignores what follows --version.
func (u *Updater) smokeTest(ctx context.Context, s *staged) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := u.Run(ctx, filepath.Join(s.folder, filepath.FromSlash(u.Exe)), "--version", "--selftest")
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		detail := strings.TrimSpace(lines[len(lines)-1])
		if detail == "" {
			detail = err.Error()
		}
		return errorf("the new version does not start: %s", detail)
	}
	if !strings.Contains(string(out), s.commit) {
		return errorf("the download is not the requested version")
	}
	for _, line := range strings.Split(string(out), "\n") {
		// "uni-vpn 0.1.<CI run> <commit>"
		if fields := strings.Fields(line); len(fields) == 3 && fields[2] == s.commit {
			s.version = fields[1]
		}
	}
	return nil
}

// Apply installs the pending version. It only moves files; the service calls it once the
// tunnel is idle and then restarts.
func (u *Updater) Apply() (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	s := u.staged
	u.pending, u.staged = "", nil
	if s == nil {
		return "", errorf("no update pending")
	}
	defer s.discard()
	// Another start went back from it while it waited (on Windows every account's daemon
	// updates the same folder).
	if s.commit == u.Skipped() {
		return "", skippedError(s.commit)
	}
	// Another account's daemon installed another version while this one waited: this one
	// would go back to an older one and drop the copy that version goes back to.
	data, _ := os.ReadFile(filepath.Join(u.Root, CommitFile))
	switch c := strings.TrimSpace(string(data)); {
	case c == s.commit && c != u.Commit:
		// Installed already (.commit goes last): a restart runs it.
		return s.commit, nil
	case c != "" && c != u.Commit:
		return "", errorf("another version was installed meanwhile")
	}
	if err := u.install(s); err != nil {
		return "", errorf("installing the update failed: %s", err)
	}
	return s.commit, nil
}

// Discard forgets the pending version.
func (u *Updater) Discard() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.staged != nil {
		u.staged.discard()
	}
	u.pending, u.staged = "", nil
}

func (u *Updater) path(rel string) string { return filepath.Join(u.Root, filepath.FromSlash(rel)) }

// install moves the files one by one: on Windows the running service has the program folder
// as its working directory, so the folder itself cannot be swapped.
func (u *Updater) install(s *staged) error {
	previous := u.InstalledFiles()
	// What a version that does not start goes back to (rollback.go).
	if err := u.savePrevious(s, previous); err != nil {
		return fmt.Errorf("keeping a copy of this version failed: %w", err)
	}
	if err := u.writeTrial(&trial{Commit: s.commit, Version: s.version, Since: time.Now().Unix()}); err != nil {
		return err
	}
	// Listed before they are in place, so a crash halfway still leaves them known.
	if err := u.writeList(union(previous, s.files)); err != nil {
		return err
	}
	// The program last: an install that stops halfway leaves the old one, which installs the
	// rest at its next check. The new one would find its commit current and never do it.
	isExe := func(rel string) bool { return fold(rel) == fold(u.Exe) }
	order := slices.DeleteFunc(slices.Clone(s.files), isExe)
	order = append(order, slices.DeleteFunc(slices.Clone(s.files), func(rel string) bool { return !isExe(rel) })...)
	for _, rel := range order {
		src := filepath.Join(s.folder, filepath.FromSlash(rel))
		// Unchanged files stay: on Windows the open app window is not moved aside for nothing.
		if same(src, u.path(rel)) {
			continue
		}
		if err := u.replace(src, u.path(rel)); err != nil {
			return err
		}
	}
	// Files an earlier version installed that this one no longer has. openconnect stays: the
	// installers put it there first, and a release without it must not leave none.
	for _, rel := range previous {
		if installersOwn(rel) {
			continue
		}
		if !slices.ContainsFunc(s.files, func(f string) bool { return fold(f) == fold(rel) }) {
			if st, err := os.Lstat(u.path(rel)); err == nil && st.Mode().IsRegular() {
				_ = u.Files.Remove(u.path(rel))
			}
		}
	}
	if err := u.writeList(s.files); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(u.Root, CommitFile), []byte(s.commit+"\n"), 0o644)
}

// installersOwn: the folders with openconnect from the installers, which the updates replace
// (openconnect/ on Windows, runtime/ next to the core on macOS) but never remove.
func installersOwn(rel string) bool {
	return strings.HasPrefix(fold(rel), "openconnect/") || strings.HasPrefix(fold(rel), "runtime/")
}

// same reports whether dest is a regular file with the content and permissions of src.
func same(src, dest string) bool {
	a, err := os.Lstat(src)
	if err != nil {
		return false
	}
	b, err := os.Lstat(dest)
	if err != nil || !b.Mode().IsRegular() || a.Size() != b.Size() || a.Mode().Perm() != b.Mode().Perm() {
		return false
	}
	x, err := os.ReadFile(src)
	if err != nil {
		return false
	}
	y, err := os.ReadFile(dest)
	return err == nil && bytes.Equal(x, y)
}

// replace puts src in place of dest. A file Windows keeps open (the running program, the
// open app window) cannot be replaced, but it can be renamed: it moves to <name>.old and
// RemoveOld deletes it at the next start.
func (u *Updater) replace(src, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	err := u.Files.Rename(src, dest)
	if err == nil || !u.Windows || !exists(dest) {
		return err
	}
	aside := ""
	for _, candidate := range oldNames(dest) {
		if !exists(candidate) || u.Files.Remove(candidate) == nil {
			aside = candidate
			break
		}
	}
	if aside == "" {
		return err
	}
	if err := u.Files.Rename(dest, aside); err != nil {
		return err
	}
	if err := u.Files.Rename(src, dest); err != nil {
		_ = u.Files.Rename(aside, dest)
		return err
	}
	// Not in use after all (or no longer): no need to wait for the next start.
	_ = u.Files.Remove(aside)
	return nil
}

// oldNames are where a file in use goes. <name>.old may itself still be in use (by the
// supervisor of an earlier update), so there are a few more.
func oldNames(path string) []string {
	names := []string{path + ".old"}
	for i := 1; i <= 9; i++ {
		names = append(names, fmt.Sprintf("%s.%d.old", path, i))
	}
	return names
}

// RemoveOld deletes the files an earlier update moved out of the way, and the folders of
// updates that were unpacked but never installed (the computer was switched off, or Windows
// ended the task). Call it at start.
func (u *Updater) RemoveOld() {
	if u.Root == "" {
		return
	}
	// The program's own, also when a rollback left no list (rollback.go).
	for _, rel := range union(u.InstalledFiles(), []string{u.Exe}) {
		if CheckPath(rel) != nil {
			continue
		}
		for _, old := range oldNames(u.path(rel)) {
			if st, err := os.Lstat(old); err == nil && st.Mode().IsRegular() {
				_ = u.Files.Remove(old)
			}
		}
	}
	if u.rootErr != "" {
		return // not an installation: the folder next to it is none of ours
	}
	folders, _ := filepath.Glob(filepath.Join(filepath.Dir(u.Root), StagePrefix+"*"))
	for _, folder := range folders {
		if st, err := os.Lstat(folder); err == nil && st.IsDir() {
			os.RemoveAll(folder)
		}
	}
}

// InstalledFiles reads the list of files the updater installed; lines that are not a plain
// relative path are skipped.
func (u *Updater) InstalledFiles() []string { return Listed(u.Root) }

// Listed is InstalledFiles of the installation at root.
func Listed(root string) []string {
	data, err := os.ReadFile(filepath.Join(root, FilesList))
	if err != nil {
		return nil
	}
	var files []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && CheckPath(line) == nil {
			files = append(files, line)
		}
	}
	return files
}

func (u *Updater) writeList(files []string) error {
	path := filepath.Join(u.Root, FilesList)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(files, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func union(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, f := range b {
		if !slices.ContainsFunc(out, func(g string) bool { return fold(g) == fold(f) }) {
			out = append(out, f)
		}
	}
	return out
}
