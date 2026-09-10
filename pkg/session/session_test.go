package session

import "testing"

// TestHasActiveSessionState pins the contract of the span-free state probe the
// dead-session cron uses as its idle guard: it reflects only whether a session
// is open, flipping with the same lastSessionID that HasActiveSession reads.
func TestHasActiveSessionState(t *testing.T) {
	if HasActiveSessionState() {
		t.Fatal("no session open yet, want false")
	}

	lastSessionID = 42
	if !HasActiveSessionState() {
		t.Fatal("session open, want true")
	}

	lastSessionID = 0
	if HasActiveSessionState() {
		t.Fatal("session closed, want false")
	}
}
