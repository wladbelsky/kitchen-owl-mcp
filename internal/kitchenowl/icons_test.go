package kitchenowl

import (
	"slices"
	"testing"
)

func TestIcons(t *testing.T) {
	icons := Icons()
	if len(icons) < 400 || !slices.IsSorted(icons) {
		t.Fatalf("expected the embedded icon list, got %d", len(icons))
	}
	if !ValidIcon("toilet_paper") || ValidIcon("toilet paper") || ValidIcon("") {
		t.Fatal("ValidIcon")
	}
	for in, want := range map[string]string{"chese": "cheese", "toilet paper": "toilet_paper", "Milk": "milk_carton"} {
		if got := SuggestIcons(in, 5); !slices.Contains(got, want) {
			t.Errorf("SuggestIcons(%q) = %v, want %q among them", in, got, want)
		}
	}
}
