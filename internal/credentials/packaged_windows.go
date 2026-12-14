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
	packagedMu    sync.Mutex
	packagedStore *FileStore
)

func packaged() CredStore {
	packagedMu.Lock()
	defer packagedMu.Unlock()
	if packagedStore == nil {
		dir := platform.ConfigDir()
		key, err := packagedKey(filepath.Join(dir, KeyFile))
		store := &FileStore{Path: filepath.Join(dir, SecretsFile), Key: key}
		if err != nil {
			// Without a key every use fails, as a locked store: the next one tries again.
			store.KeyErr = &LockedError{"The key of the secrets file could not be unsealed: " + err.Error()}
			return store
		}
		packagedStore = store
	}
	return packagedStore
}

// packagedKey reads the key, or makes one; a second process making one at the same time
// reads the first's. A key that is empty (a power cut before the write) or that this account
// can no longer unseal (a password reset by an administrator) is replaced, and the secrets it
// sealed are dropped, so setup asks for them again, as on the phones. Any other DPAPI error
// may pass (unopenable): the key stays, and the next use tries again.
func packagedKey(path string) ([]byte, error) {
	for range 3 {
		sealed, err := os.ReadFile(path)
		if err == nil {
			key, err := dpapi(sealed, false)
			if err == nil && len(key) == chacha20poly1305.KeySize {
				return key, nil
			}
			if err != nil && !unopenable(err) {
				return nil, err
			}
			if err := dropKey(path); err != nil {
				return nil, err
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		key := make([]byte, chacha20poly1305.KeySize)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		sealed, err = dpapi(key, true)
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

// dropKey removes the secrets file, then the key: never a new key beside the old secrets.
func dropKey(path string) error {
	for _, name := range []string{filepath.Join(filepath.Dir(path), SecretsFile), path} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func dpapi(data []byte, seal bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errEmpty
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
