package credentials

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/sys/windows"

	"github.com/DavidVinu/uni-vpn/internal/platform"
)

// KeyFile holds the Windows package's FileStore key, sealed for this Windows account (DPAPI).
// Both files are new in the package's AppData, which Windows keeps per package and deletes
// when the app is removed; Credential Manager entries would stay (MSIX runs no uninstaller).
const KeyFile = "secrets.key"

var (
	packagedOnce  sync.Once
	packagedStore *FileStore
)

func packaged() CredStore {
	packagedOnce.Do(func() {
		dir := platform.ConfigDir()
		key, _ := packagedKey(filepath.Join(dir, KeyFile))
		packagedStore = &FileStore{Path: filepath.Join(dir, SecretsFile), Key: key}
	})
	return packagedStore
}

// packagedKey reads the key, or makes one; a second process making one at the same time
// reads the first's.
func packagedKey(path string) ([]byte, error) {
	for range 2 {
		if sealed, err := os.ReadFile(path); err == nil {
			return dpapi(sealed, false)
		}
		key := make([]byte, chacha20poly1305.KeySize)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		sealed, err := dpapi(key, true)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		_, err = f.Write(sealed)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
			return nil, err
		}
		return key, nil
	}
	return nil, errors.New("no key")
}

func dpapi(data []byte, seal bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if seal {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
