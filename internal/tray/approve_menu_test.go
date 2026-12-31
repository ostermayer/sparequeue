package tray

import (
	"strings"
	"testing"
)

func TestHubTrayOffersApproveButton(t *testing.T) {
	items := menu(View{
		Hub:     true,
		Pending: []PendingItem{{Name: "gpu-1", Address: "10.0.0.2"}},
	})
	foundApprove := false
	var walk func([]Item)
	walk = func(list []Item) {
		for _, it := range list {
			if it.Action == "open" && strings.Contains(strings.ToLower(it.Label), "approve") {
				foundApprove = true
			}
			walk(it.Children)
		}
	}
	walk(items)
	if !foundApprove {
		t.Fatal("hub tray has no clickable approve action for pending worker")
	}
}
