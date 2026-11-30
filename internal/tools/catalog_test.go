package tools

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"  Туалетная   Бумага ": "туалетная бумага",
		"Ёжик":                  "ежик",
		"Crème fraîche":         "creme fraiche",
		"Milch 3,5%":            "milch 3 5",
		"Weißbier":              "weissbier",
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
		{"туалетка", "Туалетная бумага"},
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
	negative := [][2]string{{"туалетка", "Молоко"}, {"eggs", "Bread"}, {"чай", "Сок"}}
	for _, p := range negative {
		if s := score(p[0], p[1]); s != 0 {
			t.Errorf("%q should not resemble %q (score %d)", p[0], p[1], s)
		}
	}
}
