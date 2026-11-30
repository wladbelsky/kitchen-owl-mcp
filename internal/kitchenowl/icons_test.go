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
	if !ValidIcon("sweet_potato") || ValidIcon("sweet potato") || ValidIcon("") {
		t.Fatal("ValidIcon")
	}
	for in, want := range map[string]string{"chese": "cheese", "sweet potato": "sweet_potato", "Milk": "milk_carton"} {
		if got := SuggestIcons(in, 5); !slices.Contains(got, want) {
			t.Errorf("SuggestIcons(%q) = %v, want %q among them", in, got, want)
		}
	}
}
