package tools

import (
	"strings"
	"testing"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"  Картофель   Фри ": "картофель фри",
		"Ёжик":               "ежик",
		"Crème fraîche":      "creme fraiche",
		"Milch 3,5%":         "milch 3 5",
		"Weißbier":           "weissbier",
	}
	for in, want := range cases {
		if got := normalize(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSimilarity(t *testing.T) {
	score := func(q, n string) int {
		q, n = normalize(q), normalize(n)
		return similarity(q, strings.Fields(q), n)
	}
	positive := [][2]string{
		{"картошка", "Картофель"},
		{"яйцо", "Яйца"},
		{"tomato", "Tomatoes"},
		{"молоко", "Кокосовое молоко"},
		{"bananna", "Banana"},
	}
	for _, p := range positive {
		if score(p[0], p[1]) == 0 {
			t.Errorf("%q should resemble %q", p[0], p[1])
		}
	}
	negative := [][2]string{{"картошка", "Молоко"}, {"eggs", "Bread"}, {"чай", "Сок"}}
	for _, p := range negative {
		if s := score(p[0], p[1]); s != 0 {
			t.Errorf("%q should not resemble %q (score %d)", p[0], p[1], s)
		}
	}
}

func TestLookupPrefersDefaultItemOnCollision(t *testing.T) {
	def := kitchenowl.Item{ID: 10, Name: "Молоко", Icon: "milk_carton", Default: true}
	dup := kitchenowl.Item{ID: 99, Name: "молоко"} // created from free text before catalog matching existed
	for _, order := range [][]kitchenowl.Item{{def, dup}, {dup, def}} {
		k := &catalog{byNorm: map[string]int{}}
		for _, it := range order {
			k.put(it)
		}
		if got := k.lookup("МОЛОКО"); got == nil || got.ID != def.ID {
			t.Fatalf("order %v: lookup = %+v, want the default item", order, got)
		}
	}
	// without a default flag: icon wins, then the older item
	k := &catalog{byNorm: map[string]int{}}
	k.put(kitchenowl.Item{ID: 5, Name: "Соль"})
	k.put(kitchenowl.Item{ID: 7, Name: "соль", Icon: "salt"})
	k.put(kitchenowl.Item{ID: 3, Name: "СОЛЬ"})
	if got := k.lookup("соль"); got.ID != 7 {
		t.Fatalf("icon should win, got %+v", got)
	}
}

func TestMergeIngredients(t *testing.T) {
	got := mergeIngredients([]Ingredient{
		{Name: "Соль", Description: "1 ч. л."},
		{Name: "Мука", Description: "200 г"},
		{Name: "соль.", Description: "щепотка", Optional: true},
		{Name: "Мука"},
	})
	if len(got) != 2 || got[0].Name != "Соль" || got[0].Description != "1 ч. л., щепотка" || got[0].Optional || got[1].Description != "200 г" {
		t.Fatalf("merge: %+v", got)
	}
}
