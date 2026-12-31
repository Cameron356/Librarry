package zlibphone

import "testing"

func TestPickCard(t *testing.T) {
	card := map[string]any{
		"title": "Test Book", "author": "Jane Doe", "ext": "epub", "dl": "/dl/1",
	}
	got := PickCard([]map[string]any{card}, map[string]any{
		"title": "Test Book", "author": "Jane Doe",
	})
	if got == nil || got["dl"] != "/dl/1" {
		t.Fatalf("pick failed: %v", got)
	}
}
