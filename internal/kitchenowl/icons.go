package kitchenowl

import (
	_ "embed"
	"sort"
	"strings"
)

// icons.txt lists the item icon names the KitchenOwl apps can render
// (generated from the frontend's item_icons.dart by scripts/update-icons.sh).
//
//go:embed icons.txt
var iconsTxt string

var iconSet = func() map[string]bool {
	m := map[string]bool{}
	for _, l := range strings.Split(iconsTxt, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			m[l] = true
		}
	}
	return m
}()

// Icons returns all known item icon names, sorted.
func Icons() []string {
	out := make([]string, 0, len(iconSet))
	for k := range iconSet {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidIcon reports whether name is a known item icon.
func ValidIcon(name string) bool { return iconSet[name] }

// SuggestIcons returns up to n known icons resembling name (typos, substrings
// and word overlap), to help fix an invalid icon.
func SuggestIcons(name string, n int) []string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.NewReplacer(" ", "_", "-", "_").Replace(name)
	words := strings.Split(name, "_")
	type scored struct {
		icon  string
		score int
	}
	var res []scored
	for icon := range iconSet {
		s := 0
		if strings.Contains(icon, name) || strings.Contains(name, icon) {
			s += 3
		}
		for _, w := range words {
			if len(w) >= 3 && strings.Contains(icon, w) {
				s++
			}
		}
		if d := editDistance(name, icon); d <= 2 {
			s += 3 - d
		}
		if s > 0 {
			res = append(res, scored{icon, s})
		}
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].score != res[j].score {
			return res[i].score > res[j].score
		}
		return res[i].icon < res[j].icon
	})
	out := []string{}
	for i := 0; i < len(res) && i < n; i++ {
		out = append(out, res[i].icon)
	}
	return out
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
