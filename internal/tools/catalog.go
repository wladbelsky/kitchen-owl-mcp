package tools

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

// The household "catalog" is KitchenOwl's item list: defaults imported for the
// household language (with icons and categories) plus items users created.
// Upstream creates a new, icon-less item for ANY name it does not know, so a
// colloquial name ("картошка") silently duplicates a catalog item
// ("Картофель"). To avoid that, names are resolved here first: an exact match is
// used as-is; otherwise nothing is written and the closest catalog items are
// returned so the agent can pick one, or explicitly create a new item
// (new_item=true) with an icon.

// ItemSpec is how tools refer to a catalog item that may have to be created.
type ItemSpec struct {
	Name     string `json:"name" jsonschema:"item name exactly as in the household's catalog (in the household language), e.g. 'Картофель', not 'картошка'. Use search_items when unsure"`
	NewItem  bool   `json:"new_item,omitempty" jsonschema:"set true only to create a NEW catalog item when no existing item fits (after a needs_choice answer or search_items)"`
	Icon     string `json:"icon,omitempty" jsonschema:"icon, e.g. 'potato', 'milk_carton', 'apple' (see get_item_options): for a new item (strongly recommended), or to fill in an existing item that has none (existing icons are never replaced; use update_item for that)"`
	Category string `json:"category,omitempty" jsonschema:"category (shop section) name or id (see get_item_options): for a new item, or to fill in an existing item that has none"`
}

// itemRef is a compact item description returned to the agent.
type itemRef struct {
	Name     string `json:"name"`
	Icon     string `json:"icon,omitempty"`
	Category string `json:"category,omitempty"`
}

// choice reports a name that was not found in the catalog.
type choice struct {
	Requested  string    `json:"requested"`
	Candidates []itemRef `json:"candidates"`
}

const incompleteHint = "The items in items_missing_icon_or_category have no icon and/or category in the KitchenOwl " +
	"catalog (KitchenOwl's own defaults lack them for some products). Offer the user to set them: call update_item " +
	"with icon/category, or pass icon/category for that ingredient/item next time (only empty fields are filled). " +
	"get_item_options lists icons and categories."

const choiceHint = "Nothing was written for the names in needs_choice: they are not in the KitchenOwl catalog. " +
	"Retry with the exact name of a fitting candidate, or, if none fits, with new_item=true and an icon " +
	"(and optionally a category, see get_item_options) to create a new catalog item."

type catalog struct {
	c      *kitchenowl.Client
	hid    int
	items  []kitchenowl.Item
	byNorm map[string]int // normalized name -> index in items
	cats   []kitchenowl.Category
	catsOK bool
}

func loadCatalog(ctx context.Context, c *kitchenowl.Client, hid int) (*catalog, error) {
	items, err := c.Items(ctx, hid)
	if err != nil {
		return nil, err
	}
	k := &catalog{c: c, hid: hid, byNorm: map[string]int{}}
	for _, it := range items {
		k.put(it)
	}
	return k, nil
}

func (k *catalog) put(it kitchenowl.Item) *kitchenowl.Item {
	k.items = append(k.items, it)
	idx := len(k.items) - 1
	key := normalize(it.Name)
	// Several items can share a normalized name (e.g. the default "Молоко" and a
	// "молоко" that upstream created from free text earlier). Exact matches must
	// resolve to the best one; the others stay visible as candidates.
	if cur, ok := k.byNorm[key]; !ok || betterItem(it, k.items[cur]) {
		k.byNorm[key] = idx
	}
	return &k.items[idx]
}

// betterItem reports whether a should win over b for the same normalized name:
// KitchenOwl defaults first, then items with an icon, then the older (lower id).
func betterItem(a, b kitchenowl.Item) bool {
	if a.Default != b.Default {
		return a.Default
	}
	if (a.Icon != "") != (b.Icon != "") {
		return a.Icon != ""
	}
	return a.ID < b.ID
}

// lookup returns the catalog item with exactly this (normalized) name.
func (k *catalog) lookup(name string) *kitchenowl.Item {
	if i, ok := k.byNorm[normalize(name)]; ok {
		return &k.items[i]
	}
	return nil
}

func (k *catalog) ref(it kitchenowl.Item) itemRef {
	r := itemRef{Name: it.Name, Icon: it.Icon}
	if it.Category != nil {
		r.Category = it.Category.Name
	} else if it.CategoryID != nil {
		if cat := k.categoryByID(*it.CategoryID); cat != nil {
			r.Category = cat.Name
		}
	}
	return r
}

// candidates returns up to n catalog items resembling name, best first.
func (k *catalog) candidates(ctx context.Context, name string, n int) []kitchenowl.Item {
	q := normalize(name)
	scores := map[int]int{}
	if q == "" {
		return nil
	}
	qWords := strings.Fields(q)
	for i, it := range k.items {
		if s := similarity(q, qWords, normalize(it.Name)); s > 0 {
			scores[i] = s
		}
	}
	// upstream search also knows unaccent / one-typo patterns
	if found, err := k.c.SearchItems(ctx, k.hid, name); err == nil {
		for _, it := range found {
			if i, ok := k.byNorm[normalize(it.Name)]; ok {
				scores[i]++
			}
		}
	}
	idx := make([]int, 0, len(scores))
	for i := range scores {
		idx = append(idx, i)
	}
	sort.Slice(idx, func(a, b int) bool {
		ia, ib := k.items[idx[a]], k.items[idx[b]]
		if scores[idx[a]] != scores[idx[b]] {
			return scores[idx[a]] > scores[idx[b]]
		}
		if (ia.Icon != "") != (ib.Icon != "") {
			return ia.Icon != ""
		}
		if len([]rune(ia.Name)) != len([]rune(ib.Name)) {
			return len([]rune(ia.Name)) < len([]rune(ib.Name))
		}
		return ia.Name < ib.Name
	})
	out := make([]kitchenowl.Item, 0, n)
	for i := 0; i < len(idx) && i < n; i++ {
		out = append(out, k.items[idx[i]])
	}
	return out
}

func (k *catalog) choiceFor(ctx context.Context, name string) choice {
	ch := choice{Requested: name, Candidates: []itemRef{}}
	for _, it := range k.candidates(ctx, name, 5) {
		ch.Candidates = append(ch.Candidates, k.ref(it))
	}
	return ch
}

// category resolves a category by id or (case-insensitive) name.
func (k *catalog) category(ctx context.Context, ref string) (*kitchenowl.Category, error) {
	if !k.catsOK {
		cats, err := k.c.Categories(ctx, k.hid)
		if err != nil {
			return nil, err
		}
		k.cats, k.catsOK = cats, true
	}
	ref = strings.TrimSpace(ref)
	if id, err := strconv.Atoi(ref); err == nil {
		for i := range k.cats {
			if k.cats[i].ID == id {
				return &k.cats[i], nil
			}
		}
	}
	for i := range k.cats {
		if normalize(k.cats[i].Name) == normalize(ref) {
			return &k.cats[i], nil
		}
	}
	names := make([]string, 0, len(k.cats))
	for _, c := range k.cats {
		names = append(names, c.Name)
	}
	return nil, fmt.Errorf("unknown category %q; available: %s", ref, strings.Join(names, ", "))
}

// validateNew checks icon and category of a spec that will create an item.
func (k *catalog) validateNew(ctx context.Context, s ItemSpec) error {
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("item name must not be empty")
	}
	if s.Icon != "" && !kitchenowl.ValidIcon(s.Icon) {
		return fmt.Errorf("unknown icon %q for %q; similar icons: %s (full list: get_item_options)",
			s.Icon, s.Name, strings.Join(kitchenowl.SuggestIcons(s.Icon, 8), ", "))
	}
	if s.Category != "" {
		if _, err := k.category(ctx, s.Category); err != nil {
			return err
		}
	}
	return nil
}

// fillFor returns the update that fills in an existing item's missing icon
// and/or category from s, validated but not yet written. KitchenOwl's default
// catalog has items without icon or category (e.g. "Куриный бульон"), and the
// agent may supply them. Values the item already has are never replaced (that
// is update_item's job), so a spec value for them is ignored, not validated.
func (k *catalog) fillFor(ctx context.Context, it *kitchenowl.Item, s ItemSpec) (*kitchenowl.ItemUpdate, error) {
	var u kitchenowl.ItemUpdate
	changed := false
	if icon := strings.TrimSpace(s.Icon); icon != "" && it.Icon == "" {
		if !kitchenowl.ValidIcon(icon) {
			return nil, fmt.Errorf("unknown icon %q for %q; similar icons: %s (full list: get_item_options)",
				icon, it.Name, strings.Join(kitchenowl.SuggestIcons(icon, 8), ", "))
		}
		u.Icon, changed = &icon, true
	}
	if s.Category != "" && !hasCategory(*it) {
		cat, err := k.category(ctx, s.Category)
		if err != nil {
			return nil, err
		}
		u.CategoryID, changed = &cat.ID, true
	}
	if !changed {
		return nil, nil
	}
	return &u, nil
}

func hasCategory(it kitchenowl.Item) bool { return it.Category != nil || it.CategoryID != nil }

// fill writes an update computed by fillFor and refreshes the cached item.
func (k *catalog) fill(ctx context.Context, it *kitchenowl.Item, u *kitchenowl.ItemUpdate) (*kitchenowl.Item, error) {
	got, err := k.c.UpdateItem(ctx, it.ID, *u)
	if err != nil {
		return nil, err
	}
	if u.Icon != nil {
		it.Icon = *u.Icon
	}
	if u.CategoryID != nil {
		it.CategoryID = u.CategoryID
		if got.Category != nil {
			it.Category = got.Category
		} else if cat := k.categoryByID(*u.CategoryID); cat != nil {
			it.Category = cat
		}
	}
	return it, nil
}

func (k *catalog) categoryByID(id int) *kitchenowl.Category {
	for i := range k.cats {
		if k.cats[i].ID == id {
			return &k.cats[i]
		}
	}
	return nil
}

// catalogNotes collects what a write tool did to the catalog, and which of the
// items it used still lack an icon or category, for the tool's answer.
type catalogNotes struct {
	created, filled, incomplete []itemRef
	seen                        map[int]bool
}

// used records an item the tool wrote to a recipe or list.
func (n *catalogNotes) used(k *catalog, it kitchenowl.Item) {
	if n.seen == nil {
		n.seen = map[int]bool{}
	}
	if n.seen[it.ID] {
		return
	}
	n.seen[it.ID] = true
	if it.Icon == "" || !hasCategory(it) {
		n.incomplete = append(n.incomplete, k.ref(it))
	}
}

// apply adds the notes to a tool result.
func (n *catalogNotes) apply(out map[string]any) {
	if len(n.created) > 0 {
		out["created_catalog_items"] = n.created
	}
	if len(n.filled) > 0 {
		out["updated_catalog_items"] = n.filled
	}
	if len(n.incomplete) > 0 {
		out["items_missing_icon_or_category"] = n.incomplete
		out["catalog_hint"] = incompleteHint
	}
}

// create adds a new item (already validated) to the catalog.
func (k *catalog) create(ctx context.Context, s ItemSpec) (*kitchenowl.Item, error) {
	var catID *int
	if s.Category != "" {
		cat, err := k.category(ctx, s.Category)
		if err != nil {
			return nil, err
		}
		catID = &cat.ID
	}
	it, err := k.c.CreateItem(ctx, k.hid, strings.TrimSpace(s.Name), s.Icon, catID)
	if err != nil {
		return nil, err
	}
	return k.put(*it), nil
}

// resolution is the outcome of resolving one ItemSpec.
type resolution struct {
	item   *kitchenowl.Item       // existing item (exact match)
	fill   *kitchenowl.ItemUpdate // icon/category to set on item, where it has none
	create bool                   // must be created (new_item=true, validated)
	choice *choice                // not found: agent has to choose
}

// resolve decides what to do with a spec without writing anything.
func (k *catalog) resolve(ctx context.Context, s ItemSpec) (resolution, error) {
	if it := k.lookup(s.Name); it != nil {
		fill, err := k.fillFor(ctx, it, s)
		return resolution{item: it, fill: fill}, err
	}
	if s.NewItem {
		if err := k.validateNew(ctx, s); err != nil {
			return resolution{}, err
		}
		return resolution{create: true}, nil
	}
	ch := k.choiceFor(ctx, s.Name)
	return resolution{choice: &ch}, nil
}

// ---- text matching -----------------------------------------------------------

// normalize lowercases, folds ё→е and common Latin diacritics, drops
// punctuation and collapses whitespace.
func normalize(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'ё':
			r = 'е'
		case 'ä', 'á', 'à', 'â', 'ã', 'å':
			r = 'a'
		case 'é', 'è', 'ê', 'ë':
			r = 'e'
		case 'í', 'ì', 'î', 'ï':
			r = 'i'
		case 'ö', 'ó', 'ò', 'ô', 'õ':
			r = 'o'
		case 'ü', 'ú', 'ù', 'û':
			r = 'u'
		case 'ß':
			b.WriteString("ss")
			space = false
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		} else {
			space = true
		}
	}
	return b.String()
}

// similarity scores how well catalog name n matches query q (both normalized).
func similarity(q string, qWords []string, n string) int {
	if n == "" {
		return 0
	}
	score := 0
	if len([]rune(n)) >= 3 && (strings.Contains(n, q) || strings.Contains(q, n)) {
		score += 4
	}
	nWords := strings.Fields(n)
	for _, qw := range qWords {
		rw := []rune(qw)
		if len(rw) < 3 {
			continue
		}
		stem := string(rw[:max(3, min(5, len(rw)-2))])
		for _, w := range nWords {
			if strings.HasPrefix(w, stem) {
				score += 3
				break
			}
		}
	}
	if rq, rn := []rune(q), []rune(n); len(rq) >= 4 && len(rn) >= len(rq)-1 {
		if levenshtein(rq, rn[:min(len(rn), len(rq))]) <= 2 {
			score += 2
		}
	}
	return score
}

func levenshtein(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
