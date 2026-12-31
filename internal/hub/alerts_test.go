package hub

import (
	"testing"
	"time"
)

func TestALaterFailureIsNeverSilent(t *testing.T) {
	start := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	failed := map[string]time.Time{"a": start}
	known, last, sent := updateNotified(nil, failed, time.Time{}, start)
	if !sent {
		t.Fatal("the first failure sent nothing")
	}
	failed["b"] = start.Add(4 * time.Minute)
	if known, last, sent = updateNotified(known, failed, last, start.Add(5*time.Minute)); sent {
		t.Error("two notifications within ten minutes")
	}
	if known, last, sent = updateNotified(known, failed, last, start.Add(10*time.Minute)); !sent {
		t.Error("the second failure stayed silent")
	}
	if _, _, sent = updateNotified(known, failed, last, start.Add(time.Hour)); sent {
		t.Error("the same failures were reported twice")
	}
}
