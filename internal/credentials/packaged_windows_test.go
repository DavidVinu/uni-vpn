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
