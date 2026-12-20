package session

import (
	"testing"
	"time"
)

// backendCondition models the exact predicate currently expressible in a
// DynamoDB condition: the backend supplies a timestamp captured before commit.
func backendCondition(expiresAt, backendNow, commitAt time.Time) bool {
	_ = commitAt // DynamoDB does not expose its commit-time clock to the predicate.
	return backendNow.Before(expiresAt)
}

func TestBackendTimestampCannotRejectNetworkDelayAfterDeadline(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := start.Add(Inactivity)
	sent := expires.Add(-time.Second)
	committed := expires.Add(time.Second)
	if !backendCondition(expires, sent, committed) {
		t.Fatal("model setup must represent a request sent before expiry")
	}
	// The condition remains true even though the only time that matters for
	// this requirement, the commit time, is after expiry.
	if committed.After(expires) && backendCondition(expires, sent, committed) != true {
		t.Fatal("unexpected model result")
	}
}

func TestFreshTimestampAfterPauseRejects(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := start.Add(Inactivity)
	pausedUntil := expires.Add(time.Second)
	if backendCondition(expires, pausedUntil, pausedUntil) {
		t.Fatal("a process that samples time after resuming must reject")
	}
}

func TestClockSkewChangesTheBoundary(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := start.Add(Inactivity)
	realCommit := expires.Add(time.Second)
	behind := realCommit.Add(-2 * time.Second)
	ahead := realCommit.Add(2 * time.Second)
	if !backendCondition(expires, behind, realCommit) {
		t.Fatal("a slow clock can accept after the real deadline")
	}
	if backendCondition(expires, ahead, realCommit) {
		t.Fatal("a fast clock should reject at this boundary")
	}
}
