package winsys

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestQuoteArgMatchesList2cmdline(t *testing.T) {
	for arg, want := range map[string]string{
		"plain":                    `plain`,
		"a b":                      `"a b"`,
		"":                         `""`,
		`C:\Program Files\x\`:      `"C:\Program Files\x\\"`,
		`say "hi"`:                 `"say \"hi\""`,
		`back\\"q`:                 `back\\\\\"q`,
		"tab\there":                "\"tab\there\"",
		`C:\Program Files\uni-vpn`: `"C:\Program Files\uni-vpn"`,
	} {
		if got := QuoteArg(arg); got != want {
			t.Errorf("QuoteArg(%q) = %s, want %s", arg, got, want)
		}
	}
}

func TestRenderTask(t *testing.T) {
	text := RenderTask(`C:\Py\pythonw.exe`, `C:\Program Files\uni-vpn\bin\uni-vpn`, `UNI\a&b`, `C:\Program Files\uni-vpn`)
	for _, want := range []string{
		`<?xml version="1.0" encoding="UTF-16"?>`,
		`<UserId>UNI\a&amp;b</UserId>`,
		`<Command>C:\Py\pythonw.exe</Command>`,
		`<Arguments>-I "C:\Program Files\uni-vpn\bin\uni-vpn" daemon</Arguments>`,
		`<RunLevel>HighestAvailable</RunLevel>`,
		`<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`,
	} {
		if !strings.Contains(text, want) {
			t.Fatal(want)
		}
	}
}

func TestRenderTaskBinaryDiffersOnlyInTheProgram(t *testing.T) {
	py := RenderTask(`C:\Py\pythonw.exe`, `C:\x\uni-vpn`, "u", `C:\w`)
	gobin := RenderTaskBinary("", `C:\Program Files\uni-vpn\uni-vpn.exe`, "u", `C:\w`)
	want := strings.Replace(strings.Replace(py, `<Command>C:\Py\pythonw.exe</Command>`,
		`<Command>C:\Program Files\uni-vpn\uni-vpn.exe</Command>`, 1),
		`<Arguments>-I C:\x\uni-vpn daemon</Arguments>`, `<Arguments>daemon</Arguments>`, 1)
	if gobin != want || py == want {
		t.Fatal(gobin)
	}
	headless := RenderTaskBinary(`C:\Windows\System32\conhost.exe`, `C:\Program Files\R&D\uni-vpn-core.exe`, "u", `C:\w`)
	want = strings.Replace(strings.Replace(py, `<Command>C:\Py\pythonw.exe</Command>`,
		`<Command>C:\Windows\System32\conhost.exe</Command>`, 1),
		`<Arguments>-I C:\x\uni-vpn daemon</Arguments>`,
		`<Arguments>--headless "C:\Program Files\R&amp;D\uni-vpn-core.exe" daemon</Arguments>`, 1)
	if headless != want {
		t.Fatal(headless)
	}
}

func TestTrustedEnv(t *testing.T) {
	current := []string{"=C:=C:\\x", "temp=C:\\T", "ComSpec=C:\\evil.exe", "Path=C:\\evil", "USERNAME=ab", "PSModulePath=x"}
	got := TrustedEnv(current, `C:\Windows\System32`, `C:\Windows`)
	want := []string{
		`TEMP=C:\T`, "USERNAME=ab",
		`SystemRoot=C:\Windows`, `windir=C:\Windows`, `ComSpec=C:\Windows\System32\cmd.exe`,
		`PATH=C:\Windows\System32;C:\Windows;C:\Windows\System32\Wbem;C:\Windows\System32\WindowsPowerShell\v1.0`,
		"PATHEXT=.COM;.EXE;.BAT;.CMD;.VBS;.JS;.WSF",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

// Task names hold for the whole computer: every account has its own.
func TestTaskName(t *testing.T) {
	if TaskName("") != "uni-vpn" || TaskName("S-1-5-21-1-2-3-1001") != "uni-vpn-S-1-5-21-1-2-3-1001" {
		t.Fatal(TaskName(""), TaskName("S-1-5-21-1-2-3-1001"))
	}
}

func TestCurrentUser(t *testing.T) {
	t.Setenv("USERDOMAIN", "UNI")
	t.Setenv("USERNAME", "ab123")
	if got := CurrentUser(); got != `UNI\ab123` {
		t.Fatal(got)
	}
	t.Setenv("USERDOMAIN", "")
	if got := CurrentUser(); got != "ab123" {
		t.Fatal(got)
	}
}

func TestUserPathComparison(t *testing.T) {
	if normcase(`C:\Tools\Uni-VPN\`) != normcase(`c:/tools/uni-vpn`) {
		t.Fatal("trailing backslash or case")
	}
	if got := pathEntries(`a;;b;`); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatal(got)
	}
}

// Task Scheduler's default priority 7 runs a task below normal, with low I/O and memory priority.
func TestTaskRunsAtNormalPriority(t *testing.T) {
	if text := RenderTaskBinary("", `C:\x\uni-vpn-core.exe`, "u", `C:\w`); !strings.Contains(text, "<Priority>4</Priority>") {
		t.Fatal(text)
	}
}

// VA-1: in the Store package the registry write in its own process can land in the package's
// private registry without an error. It is checked from outside, and reg.exe writes it then.
func TestProxyWriteCheckedFromOutside(t *testing.T) {
	const url = "http://127.0.0.1:1081/proxy.pac?v=7"
	var real, private string
	inProcess := func(virtualized bool) func(string) error {
		return func(u string) error {
			if virtualized {
				private = u
			} else {
				real = u
			}
			return nil
		}
	}
	readOutside := func() (string, error) { return real, nil }
	outside := func(u string) error { real = u; return nil }
	if how, err := proxyWriteChecked(url, inProcess(false), readOutside, outside); how != "in-process" || err != nil || real != url {
		t.Fatal(how, err, real)
	}
	real = ""
	if how, err := proxyWriteChecked(url, inProcess(true), readOutside, outside); how != "reg.exe" || err != nil || real != url || private != url {
		t.Fatal(how, err, real)
	}
	// Removing too.
	if how, err := proxyWriteChecked("", inProcess(true), readOutside, outside); how != "reg.exe" || err != nil || real != "" {
		t.Fatal(how, err, real)
	}
	// reg.exe cannot run (S mode): the write stands.
	real = ""
	cannot := func() (string, error) { return "", errors.New("blocked") }
	if how, err := proxyWriteChecked(url, inProcess(false), cannot, outside); how != "in-process" || err != nil {
		t.Fatal(how, err)
	}
	// Both fail: an error.
	real = ""
	refused := func(string) error { return errors.New("refused") }
	if _, err := proxyWriteChecked(url, inProcess(true), readOutside, refused); err == nil {
		t.Fatal("no error")
	}
	if _, err := proxyWriteChecked(url, refused, readOutside, refused); err == nil {
		t.Fatal("no error")
	}
}

func TestRegValue(t *testing.T) {
	out := "\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings\r\n" +
		"    ProxyEnable    REG_DWORD    0x0\r\n    AutoConfigURL    REG_SZ    http://127.0.0.1:1081/proxy.pac?v=7\r\n" +
		"    ProxyOverride    REG_SZ    \r\n\r\n"
	if got := regValue(out, "AutoConfigURL"); got != "http://127.0.0.1:1081/proxy.pac?v=7" {
		t.Fatalf("%q", got)
	}
	if got := regValue(out, "ProxyOverride"); got != "" {
		t.Fatalf("%q", got)
	}
	if got := regValue(out, "ProxyServer"); got != "" {
		t.Fatalf("%q", got)
	}
}
