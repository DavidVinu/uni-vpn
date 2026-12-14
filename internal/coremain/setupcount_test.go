package coremain

import (
	"os"
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/daemon"
)

func TestSetupCountURLFollowsTheEnvironment(t *testing.T) {
	for value, want := range map[string]string{
		"off":                      "",
		"":                         "",
		"http://127.0.0.1:9/ping/": "http://127.0.0.1:9/ping/",
	} {
		t.Setenv("UNI_VPN_SETUP_COUNT_URL", value)
		if got := setupCountURL(); got != want {
			t.Errorf("%q: %q, want %q", value, got, want)
		}
	}
}

func TestSetupCountURLDefaultsToTheDownloadSite(t *testing.T) {
	t.Setenv("UNI_VPN_SETUP_COUNT_URL", "") // restored afterwards; unset for this test
	unsetenv(t, "UNI_VPN_SETUP_COUNT_URL")
	if got := setupCountURL(); got != daemon.SetupCountURL {
		t.Fatalf("%q", got)
	}
}

func unsetenv(t *testing.T, name string) {
	t.Helper()
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}
