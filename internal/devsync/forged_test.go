package devsync

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// forgeRow writes key in the group as the thief: with its own public key, at t, by writer.
func forgeRow(t *testing.T, ctx context.Context, thief device, key, name string, at int64, writer string) {
	t.Helper()
	k, _ := thief.loadKeys(ctx)
	doc, version, err := thief.fetch(ctx, k.group())
	if err != nil {
		t.Fatal(err)
	}
	dv := Device{Name: name, Platform: "linux"}
	if r, ok := doc.Entries[key]; ok {
		json.Unmarshal(r.V, &dv)
	}
	dv.Pub = k.private().PublicKey().Bytes()
	doc.Entries[key] = Entry{V: mustJSON(dv), T: at, D: writer}
	if _, err := thief.Engine.store(ctx, k.group(), version, doc, false); err != nil {
		t.Fatal(err)
	}
}

// thiefReads: the removed device opens a key sealed in the old group's forwarding note.
func thiefReads(t *testing.T, ctx context.Context, thief device, old group) []string {
	t.Helper()
	k, _ := thief.loadKeys(ctx)
	moved, _, err := thief.fetch(ctx, old)
	if err != nil || moved.Moved == nil {
		t.Fatalf("no forwarding note: %v", err)
	}
	var opened []string
	for id, sealed := range moved.Moved.Keys {
		if _, err := unbox(k.private(), sealed); err == nil {
			opened = append(opened, id)
		}
	}
	return opened
}

func threeDevices(t *testing.T, ctx context.Context) (laptop, desktop, stolen device) {
	_, url := startRelay(t)
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	laptop = newDevice(t, url, "Laptop", setUpLaptop(), c)
	desktop = newDevice(t, url, "Desktop", newLocal(false, nil), c)
	stolen = newDevice(t, url, "Stolen", newLocal(false, nil), c)
	pair(t, ctx, laptop, desktop)
	pair(t, ctx, laptop, stolen)
	if err := desktop.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	return
}

// A stolen device puts its own public key under another device's id, dated ahead and with a
// writer id that is not that device's. Removing the stolen device must still shut it out, and
// the honest device keeps syncing.
func TestStolenDeviceCannotTakeAnotherDevicesRow(t *testing.T) {
	ctx := context.Background()
	laptop, desktop, stolen := threeDevices(t, ctx)
	desktopID := otherID(laptop.Engine, "Desktop")
	stolenID := otherID(laptop.Engine, "Stolen")
	k, _ := stolen.loadKeys(ctx)
	old := k.group()
	forgeRow(t, ctx, stolen, DevicePrefix+desktopID, "", time.Unix(4_000_000_000, 0).UnixMilli(), "ffffffffffffffff")
	for _, d := range []device{laptop, desktop} {
		if err := d.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// The desktop took its row back.
	doc, _, _ := laptop.fetch(ctx, old)
	if r := doc.Entries[DevicePrefix+desktopID]; r.D != desktopID {
		t.Fatalf("desktop row still by %s", r.D)
	}
	if got := names(laptop.Engine); !slices.Equal(got, []string{"Laptop", "Desktop", "Stolen"}) {
		t.Fatalf("list %v", got)
	}
	if err := laptop.Remove(ctx, stolenID); err != nil {
		t.Fatal(err)
	}
	if opened := thiefReads(t, ctx, stolen, old); len(opened) > 0 {
		t.Fatalf("removed device opens the new key of %v", opened)
	}
	laptop.local.set(KeyPassword, "new-password-after-theft")
	laptop.Notify(KeyPassword)
	for _, d := range []device{laptop, desktop} {
		if err := d.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if desktop.local.get(KeyPassword) != `"new-password-after-theft"` || !desktop.Status().On {
		t.Fatalf("desktop lost the group: %s", desktop.local.get(KeyPassword))
	}
}

// The forged row carries the desktop's own id as writer, and the removal comes before the
// desktop's next round: the key first seen for the desktop is the one sealed for.
func TestRemovalSealsForTheKeyFirstSeen(t *testing.T) {
	ctx := context.Background()
	laptop, desktop, stolen := threeDevices(t, ctx)
	if err := laptop.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	desktopID := otherID(laptop.Engine, "Desktop")
	stolenID := otherID(laptop.Engine, "Stolen")
	k, _ := stolen.loadKeys(ctx)
	old := k.group()
	forgeRow(t, ctx, stolen, DevicePrefix+desktopID, "", time.Unix(4_000_000_000, 0).UnixMilli(), desktopID)
	if err := laptop.Remove(ctx, stolenID); err != nil {
		t.Fatal(err)
	}
	if opened := thiefReads(t, ctx, stolen, old); len(opened) > 0 {
		t.Fatalf("removed device opens the new key of %v", opened)
	}
	laptop.local.set(KeyLanguage, "fr")
	for _, d := range []device{laptop, desktop} {
		if err := d.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if desktop.local.get(KeyLanguage) != `"fr"` {
		t.Fatal("desktop lost the group")
	}
}

// A row added by one device for another id is no device: not listed, no key sealed for it.
func TestRowWrittenForAnotherIDIsNoDevice(t *testing.T) {
	ctx := context.Background()
	laptop, _, stolen := threeDevices(t, ctx)
	stolenID := otherID(laptop.Engine, "Stolen")
	k, _ := stolen.loadKeys(ctx)
	old := k.group()
	forgeRow(t, ctx, stolen, DevicePrefix+"0123456789abcdef", "Ghost", laptop.nowMS(), stolenID)
	if err := laptop.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := names(laptop.Engine); slices.Contains(got, "Ghost") {
		t.Fatalf("list %v", got)
	}
	if err := laptop.Remove(ctx, stolenID); err != nil {
		t.Fatal(err)
	}
	if opened := thiefReads(t, ctx, stolen, old); len(opened) > 0 {
		t.Fatalf("removed device opens the new key of %v", opened)
	}
}
