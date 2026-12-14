package messages

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidVinu/uni-vpn/internal/i18n"
)

// The catalog must match uni_vpn/messages.py: ids, texts and actions.
func TestSameAsThePythonCatalog(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	cmd := exec.Command(python, "-c", `import json
from uni_vpn import messages
print(json.dumps({k: [str(v), v.action] for k, v in messages.all_messages().items()}))`)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Skip("python core not importable:", err)
	}
	var want map[string][2]*string
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	got := All()
	if len(got) != len(want) {
		t.Fatalf("%d messages, Python has %d", len(got), len(want))
	}
	for id, w := range want {
		m, ok := got[id]
		action := ""
		if w[1] != nil {
			action = *w[1]
		}
		if !ok || m.Text != *w[0] || m.Action != action {
			t.Errorf("%s: %+v, Python %q %q", id, m, *w[0], action)
		}
	}
}

// Once nothing tries again, a message is shown without "Uni VPN tries again." (status
// last_error). The page and the phones find the key by its English text: no two msg keys
// share one.
func TestReasonIsTheMessageWithoutTriesAgain(t *testing.T) {
	for id, m := range All() {
		r := m.Reason().String()
		if !strings.HasPrefix(m.Text, r) || strings.Contains(r, "tries again") {
			t.Errorf("%s: reason %q of %q", id, r, m.Text)
		}
	}
	if r := ConnectFailed.Reason().String(); r != "Could not connect to your university." {
		t.Error(r)
	}
	seen := map[string]string{}
	for key, text := range i18n.Catalog(i18n.Source) {
		if strings.HasPrefix(key, KeyPrefix) {
			if other, ok := seen[text]; ok {
				t.Errorf("%s and %s: %q", key, other, text)
			}
			seen[text] = key
		}
	}
}
