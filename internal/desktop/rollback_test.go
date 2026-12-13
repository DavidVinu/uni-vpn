package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/updater"
)

type redirect struct{ target *url.URL }

func (rt redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = rt.target.Scheme, rt.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

// A Mac set up from the .pkg has no app window next to the core; the first update adds
// desktop/Uni VPN.app and the new core points the login item at it (UseUpdatedApp, in Extend).
// When that version goes back, the added app is deleted with its folders, and the old core's
// UseUpdatedApp points the login item at the .pkg's app again.
func TestGoingBackFromTheFirstUpdatedMacApp(t *testing.T) {
	const commitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const commitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	h := newHarness(t, "darwin")
	root := h.d.Root
	// The .pkg's app in /Applications and the user's copy of its app folder (uni-vpn-open).
	touch(t, filepath.Join(h.d.PackageDir, "..", "MacOS", AppName), "pkg app")
	touch(t, filepath.Join(h.d.PackageDir, "app", "bin", "uni-vpn-core"), "pkg core")
	touch(t, filepath.Join(root, "bin", "uni-vpn-core"), "old core")
	touch(t, filepath.Join(root, ".package"), h.d.PackageDir)
	touch(t, filepath.Join(root, ".commit"), commitA+"\n")
	pkgApp := h.d.PackagedApp()
	if pkgApp == "" {
		t.Fatal("no packaged app")
	}
	touch(t, h.d.LoginPath(), LoginPlist(filepath.Join(pkgApp, "Contents", "MacOS", AppName)))

	// The release zip of the first update: core plus the app window.
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range map[string]string{"bin/uni-vpn-core": "new core", UpdatedAppFile("darwin"): "new app",
		"desktop/Uni VPN.app/Contents/Info.plist": "plist"} {
		fh := &zip.FileHeader{Name: name, Method: zip.Deflate}
		fh.SetMode(0o755)
		out, _ := w.CreateHeader(fh)
		out.Write([]byte(body))
	}
	w.Close()
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	zipName := updater.ZipName("darwin", "arm64")
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "core-manifest.json") {
			json.NewEncoder(rw).Encode(updater.Manifest{Commit: commitB,
				Files: map[string]updater.FileDigest{zipName: {SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}}})
			return
		}
		rw.Write(data)
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	mk := func(commit string) *updater.Updater {
		return &updater.Updater{Root: root, Commit: commit, GOOS: "darwin", GOARCH: "arm64", Exe: "bin/uni-vpn-core",
			Client: &http.Client{Transport: redirect{target}}, Files: osFiles{},
			Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				return []byte("uni-vpn 0.1.2 " + commitB + "\n"), nil
			}}
	}
	x := mk(commitA)
	if c, err := x.Check(context.Background()); err != nil || c != commitB {
		t.Fatal(c, err)
	}
	if _, err := x.Apply(); err != nil {
		t.Fatal(err)
	}
	// The new core starts: its Extend points the login item at the updated app.
	y := mk(commitB)
	if back, err := y.StartTrial(time.Now(), time.Time{}); back != "" || err != nil {
		t.Fatal(back, err)
	}
	h.d.UseUpdatedApp()
	updatedProgram := filepath.Join(root, filepath.FromSlash(UpdatedAppFile("darwin")))
	if read(h.d.LoginPath()) != LoginPlist(updatedProgram) {
		t.Fatal("login item not moved", read(h.d.LoginPath()))
	}
	// ... and then crashes (sync, first tick) three more times: back to the previous version.
	var back string
	for i := 1; i <= 3; i++ {
		back, _ = y.StartTrial(time.Now().Add(time.Duration(i)*15*time.Second), time.Time{})
	}
	if back != commitB {
		t.Fatal("no rollback", back)
	}
	if _, err := os.Stat(updatedProgram); err == nil {
		t.Fatal("added app still there")
	}
	// The old core starts again.
	h.d.UseUpdatedApp()
	if got := read(h.d.LoginPath()); got != LoginPlist(filepath.Join(pkgApp, "Contents", "MacOS", AppName)) {
		t.Fatal("login item not back on the .pkg's app:", got)
	}
	if _, err := os.Stat(filepath.Join(root, "desktop")); err == nil {
		t.Fatal("hollow app left behind")
	}
	// A login item the user set to something else stays.
	touch(t, h.d.LoginPath(), "mine")
	h.d.UseUpdatedApp()
	if read(h.d.LoginPath()) != "mine" {
		t.Fatal("changed")
	}
}

type osFiles struct{}

func (osFiles) Rename(a, b string) error { return os.Rename(a, b) }
func (osFiles) Remove(a string) error    { return os.Remove(a) }
