package credentials

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The package's key is sealed for this account and read back the same; the sealed file is not
// the key.
func TestPackagedKeyIsSealedAndKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", KeyFile)
	key, err := packagedKey(path)
	if err != nil || len(key) != 32 {
		t.Fatal(key, err)
	}
	again, err := packagedKey(path)
	if err != nil || !bytes.Equal(key, again) {
		t.Fatal("another key", err)
	}
	sealed, _ := os.ReadFile(path)
	if bytes.Contains(sealed, key) {
		t.Fatal("key in the clear")
	}
	store := &FileStore{Path: filepath.Join(filepath.Dir(path), SecretsFile), Key: again}
	if err := store.Write("uni-vpn:ab123", "ab123", []byte("pw"), ""); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read("uni-vpn:ab123"); err != nil || string(got) != "pw" {
		t.Fatal(got, err)
	}
}

// A key file that is empty (a power cut before the write) or that DPAPI cannot open is
// replaced, and the secrets sealed with the old key are dropped: setup asks for them again.
func TestPackagedKeyThatCannotBeOpenedIsReplaced(t *testing.T) {
	for name, content := range map[string][]byte{"empty": {}, "damaged": []byte("not sealed by DPAPI")} {
		dir := t.TempDir()
		path, secrets := filepath.Join(dir, KeyFile), filepath.Join(dir, SecretsFile)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secrets, []byte(`{"uni-vpn:ab123":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		key, err := packagedKey(path)
		if err != nil || len(key) != 32 {
			t.Fatal(name, key, err)
		}
		if _, err := os.Stat(secrets); !os.IsNotExist(err) {
			t.Fatal(name, "old secrets kept", err)
		}
		again, err := packagedKey(path)
		if err != nil || !bytes.Equal(key, again) {
			t.Fatal(name, "new key not kept", err)
		}
		store := &FileStore{Path: secrets, Key: again}
		if err := store.Write("uni-vpn:ab123", "ab123", []byte("pw"), ""); err != nil {
			t.Fatal(name, err)
		}
		if got, err := store.Read("uni-vpn:ab123"); err != nil || string(got) != "pw" {
			t.Fatal(name, got, err)
		}
	}
}
