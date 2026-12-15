package main

import (
	"log/slog"
	"sync"
	"testing"
	"time"
)

type windowsHarness struct {
	a        *appWindows
	mu       sync.Mutex
	restarts int
	handed   int
	found    bool
}

func newWindowsHarness() *windowsHarness {
	h := &windowsHarness{found: true}
	h.a = &appWindows{
		restart:  func(int) bool { h.mu.Lock(); h.restarts++; h.mu.Unlock(); return true },
		handOver: func() bool { h.mu.Lock(); defer h.mu.Unlock(); h.handed++; return h.found },
		log:      slog.New(slog.DiscardHandler),
		wait:     10 * time.Millisecond,
	}
	return h
}

func (h *windowsHarness) settle() (restarts, handed int) {
	time.Sleep(60 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.restarts, h.handed
}

func TestAppWindowOfAnEarlierVersionIsSwitchedOnce(t *testing.T) {
	h := newWindowsHarness()
	h.a.polled(1081, false)
	h.a.polled(1081, false)
	if r, o := h.settle(); r != 1 || o != 0 {
		t.Fatal("not switched exactly once", r, o)
	}
	h.a.polled(1081, false)
	if r, _ := h.settle(); r != 1 {
		t.Fatal("switched again")
	}
}

// Opening the copy in /Applications (Launchpad, Spotlight, a uni-vpn:// link) while the updated
// menu bar item runs ended that item too: only the old copy ends.
func TestAnOldCopyOpenedNextToTheUpdatedWindowIsHandedOver(t *testing.T) {
	h := newWindowsHarness()
	h.a.polled(1081, true) // the updated menu bar item asks
	h.a.polled(1081, false)
	if r, o := h.settle(); r != 0 || o != 1 {
		t.Fatal("restarts", r, "hand-overs", o)
	}
	// Opened again later: handed over again.
	h.a.polled(1081, true)
	h.a.polled(1081, false)
	if r, o := h.settle(); r != 0 || o != 2 {
		t.Fatal("restarts", r, "hand-overs", o)
	}
}

func TestTheUpdatedWindowShowingUpDuringTheWaitCounts(t *testing.T) {
	h := newWindowsHarness()
	h.a.wait = 40 * time.Millisecond
	h.a.polled(1081, false) // the old copy asks first after the service started
	time.Sleep(10 * time.Millisecond)
	h.a.polled(1081, true)
	if r, o := h.settle(); r != 0 || o != 1 {
		t.Fatal("restarts", r, "hand-overs", o)
	}
}

func TestAnOldWindowAfterTheUpdatedOneWentAwayIsSwitched(t *testing.T) {
	h := newWindowsHarness()
	now := time.Now()
	h.a.now = func() time.Time { return now }
	h.a.polled(1081, true)
	now = now.Add(currentWindowFresh + time.Second)
	h.a.polled(1081, false)
	if r, o := h.settle(); r != 1 || o != 0 {
		t.Fatal("restarts", r, "hand-overs", o)
	}
}

func TestACopyThatCannotBeEndedIsNotTriedEveryPoll(t *testing.T) {
	h := newWindowsHarness()
	h.found = false
	for i := 0; i < 3; i++ {
		h.a.polled(1081, true)
		h.a.polled(1081, false)
		h.settle()
	}
	if _, o := h.settle(); o != 1 {
		t.Fatal("hand-overs", o)
	}
}

// RA1-2: the updated menu bar item's 3 s timer can be throttled (App Nap) past
// currentWindowFresh. While its process runs, an old copy is still handed over: RestartApp would
// end that item too and bring it back without the window the user asked for.
func TestAnOldCopyIsHandedOverWhileTheUpdatedAppRunsEvenIfItPolledLongAgo(t *testing.T) {
	h := newWindowsHarness()
	now := time.Now()
	h.a.now = func() time.Time { return now }
	h.a.updatedRunning = func() bool { return true }
	h.a.polled(1081, true)
	now = now.Add(currentWindowFresh + time.Second)
	h.a.polled(1081, false)
	if r, o := h.settle(); r != 0 || o != 1 {
		t.Fatal("restarts", r, "hand-overs", o)
	}
	// Not running: the old item from before the update, switched once.
	h.a.updatedRunning = func() bool { return false }
	now = now.Add(2 * time.Minute)
	h.a.polled(1081, false)
	if r, o := h.settle(); r != 1 || o != 1 {
		t.Fatal("restarts", r, "hand-overs", o)
	}
}
