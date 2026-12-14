//go:build windows

package winsys

// Checks against the real Windows APIs (CI: windows-latest).

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The test binary doubles as the processes the Ctrl+C tests need.
func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "__ctrl-c" {
		pid, _ := strconv.Atoi(os.Args[2])
		os.Exit(CtrlCHelper(pid))
	}
	if len(os.Args) >= 2 && os.Args[1] == "__sleeper" {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt)
		select {
		case <-c:
			os.Exit(7)
		case <-time.After(30 * time.Second):
			os.Exit(0)
		}
	}
	if len(os.Args) >= 3 && os.Args[1] == "__job" {
		// A service with its job: it starts a child that stays in the job, says its pid, and
		// ends when stdin closes.
		if !KillChildrenWithUs() {
			os.Exit(2)
		}
		if os.Args[2] == "keep" && !ChildrenEndWithUs(false) {
			os.Exit(3)
		}
		child := exec.Command(os.Args[0], "__sleeper")
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		fmt.Println(child.Process.Pid)
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestProxyRoundtrip(t *testing.T) {
	before, err := ProxyGet()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ProxySet(before) })
	if err := ProxySet("http://127.0.0.1:1081/proxy.pac"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ProxyGet(); got != "http://127.0.0.1:1081/proxy.pac" {
		t.Fatal(got)
	}
	if err := ProxySet(""); err != nil {
		t.Fatal(err)
	}
	if got, _ := ProxyGet(); got != "" {
		t.Fatal(got)
	}
	if err := ProxySet(""); err != nil { // removing a missing value is fine
		t.Fatal(err)
	}
}

func TestUserPathRoundtrip(t *testing.T) {
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("uni-vpn-test-%d", time.Now().UnixNano()))
	t.Cleanup(func() { RemoveUserPath(dir) })
	if added, err := AddUserPath(dir); !added || err != nil {
		t.Fatal(added, err)
	}
	if added, _ := AddUserPath(dir + `\`); added {
		t.Fatal("added twice")
	}
	if err := RemoveUserPath(dir); err != nil {
		t.Fatal(err)
	}
	if added, _ := AddUserPath(dir); !added {
		t.Fatal("not added after removal")
	}
}

func TestSystemDirsComeFromTheAPI(t *testing.T) {
	system, windowsDir, err := SystemDirs()
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(system, "netsh.exe")); err != nil || !st.Mode().IsRegular() {
		t.Fatal(system, err)
	}
	if st, err := os.Stat(windowsDir); err != nil || !st.IsDir() {
		t.Fatal(windowsDir, err)
	}
}

func ctrlCReachesAProcessWithItsOwnConsole(t *testing.T) {
	cmd := exec.Command(os.Args[0], "__sleeper")
	HiddenNewConsole(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	time.Sleep(time.Second) // until the child has installed its Ctrl+C handler
	if !SendCtrlC(cmd.Process.Pid, 5*time.Second, os.Args[0], "__ctrl-c") {
		t.Fatal("SendCtrlC failed")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		if code := cmd.ProcessState.ExitCode(); code != 7 {
			t.Fatal("exit code", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("child did not exit")
	}
}

func TestCtrlCReachesAProcessWithItsOwnConsole(t *testing.T) {
	ctrlCReachesAProcessWithItsOwnConsole(t)
}

func TestCtrlCStillReachesChildrenAfterAllowingIt(t *testing.T) {
	AllowCtrlCForChildren()
	ctrlCReachesAProcessWithItsOwnConsole(t)
}

func TestAwakeClockAdvances(t *testing.T) {
	first := AwakeSeconds()
	time.Sleep(200 * time.Millisecond)
	if AwakeSeconds()-first <= 0.1 {
		t.Fatal("awake clock did not advance")
	}
}

func TestTaskXMLIsAcceptedByTaskScheduler(t *testing.T) {
	if !IsAdmin() {
		t.Skip("creating a task with the highest run level needs administrator rights")
	}
	name := fmt.Sprintf("uni-vpn-test-%08x", time.Now().UnixNano()&0xffffffff)
	exe, _ := os.Executable()
	xmlFile := filepath.Join(t.TempDir(), "task.xml")
	text := strings.ReplaceAll(RenderTaskBinary(Conhost(), exe, CurrentUser(), filepath.Dir(exe)), "\n", "\r\n")
	data := []byte{0xFF, 0xFE}
	for _, r := range text {
		data = append(data, byte(r), byte(r>>8)) // ASCII and BMP paths only
	}
	if err := os.WriteFile(xmlFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("schtasks", "/Create", "/TN", name, "/XML", xmlFile, "/F").CombinedOutput()
	t.Cleanup(func() { exec.Command("schtasks", "/Delete", "/TN", name, "/F").Run() })
	if err != nil {
		t.Fatal(string(out), err)
	}
	query, _ := exec.Command("schtasks", "/Query", "/TN", name, "/XML").Output()
	if !strings.Contains(string(query), "HighestAvailable") {
		t.Fatal(string(query))
	}
}

// Repair's setup stays in the service's job when an outer job does not let it leave; the
// service it ends must not take it along then (ChildrenEndWithUs), and otherwise does.
func TestChildrenEndWithUsUnlessKept(t *testing.T) {
	for _, mode := range []string{"kill", "keep"} {
		helper := exec.Command(os.Args[0], "__job", mode)
		stdin, err := helper.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := helper.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := helper.Start(); err != nil {
			t.Fatal(err)
		}
		var pid uint32
		if _, err := fmt.Fscan(out, &pid); err != nil {
			helper.Wait()
			t.Fatalf("%s: no child (exit %d): %v", mode, helper.ProcessState.ExitCode(), err)
		}
		child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			t.Fatal(err)
		}
		stdin.Close()
		helper.Wait()
		event, _ := windows.WaitForSingleObject(child, 3000)
		ended := event == windows.WAIT_OBJECT_0
		windows.TerminateProcess(child, 1)
		windows.CloseHandle(child)
		if ended != (mode == "kill") {
			t.Errorf("%s: the child ended with the service: %v", mode, ended)
		}
	}
}

func TestKillChildrenWithUs(t *testing.T) {
	// In a fresh test process the job is new; a second call nests another job (Windows 8+).
	if !KillChildrenWithUs() {
		t.Fatal("job object not set up")
	}
}

// A manual proxy counts only while ProxyEnable is 1.
func TestProxyManual(t *testing.T) {
	path := `Software\uni-vpn-test-` + strconv.Itoa(os.Getpid())
	key, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.DeleteKey(registry.CURRENT_USER, path)
	defer key.Close()
	key.SetStringValue("ProxyServer", "http=h:1;https=h:2")
	key.SetStringValue("ProxyOverride", "<local>;*.corp")
	if server, override := proxyManual(key); server != "" || override != "" {
		t.Fatal("no ProxyEnable:", server, override)
	}
	key.SetDWordValue("ProxyEnable", 0)
	if server, _ := proxyManual(key); server != "" {
		t.Fatal("off:", server)
	}
	key.SetDWordValue("ProxyEnable", 1)
	if server, override := proxyManual(key); server != "http=h:1;https=h:2" || override != "<local>;*.corp" {
		t.Fatal(server, override)
	}
	if _, _, err := ProxyManualGet(); err != nil {
		t.Fatal(err)
	}
}
