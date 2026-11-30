package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

type searchItemsIn struct {
	HouseholdArg
	Queries []string `json:"queries" jsonschema:"1-20 item names to look up, e.g. ['туалетка', 'молоко 2.5%']; colloquial names are fine"`
}

type itemSearchResult struct {
	Query      string    `json:"query"`
	Exact      *itemRef  `json:"exact,omitempty"`
	Candidates []itemRef `json:"candidates"`
}

type updateItemIn struct {
	HouseholdArg
	Item           string `json:"item" jsonschema:"catalog item to change: exact name or id"`
	NewName        string `json:"new_name,omitempty" jsonschema:"rename the item"`
	Icon           string `json:"icon,omitempty" jsonschema:"set the icon (see get_item_options)"`
	Category       string `json:"category,omitempty" jsonschema:"set the category (name or id, see get_item_options)"`
	MergeDuplicate string `json:"merge_duplicate,omitempty" jsonschema:"exact name or id of a DUPLICATE item to merge into this one: its shopping-list and recipe entries move to this item and the duplicate is deleted"`
}

// findItem resolves an item reference given as id or exact (normalized) name.
func (k *catalog) findItem(ref string) (*kitchenowl.Item, error) {
	ref = strings.TrimSpace(ref)
	if id, err := strconv.Atoi(ref); err == nil {
		for i := range k.items {
			if k.items[i].ID == id {
				return &k.items[i], nil
			}
		}
	}
	if it := k.lookup(ref); it != nil {
		return it, nil
	}
	return nil, fmt.Errorf("no catalog item %q (use the exact name or id from search_items)", ref)
}

func (t *toolset) registerItems(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "search_items",
		Description: "Look up names in the household's item catalog (KitchenOwl's predefined products in the household " +
			"language, with icons and categories, plus items created by users). For each query returns the exact match " +
			"(if any) and similar items. Use it to translate colloquial names (e.g. 'туалетка' -> 'Туалетная бумага') " +
			"before adding to shopping lists or recipes.",
		Annotations: readOnly("Search item catalog"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in searchItemsIn) (any, error) {
		if len(in.Queries) == 0 || len(in.Queries) > 20 {
			return nil, errors.New("pass 1 to 20 queries")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		k, err := loadCatalog(ctx, c, hid)
		if err != nil {
			return nil, err
		}
		out := make([]itemSearchResult, 0, len(in.Queries))
		for _, q := range in.Queries {
			r := itemSearchResult{Query: q, Candidates: []itemRef{}}
			if it := k.lookup(q); it != nil {
				ref := k.ref(*it)
				r.Exact = &ref
			}
			for _, it := range k.candidates(ctx, q, 6) {
				if r.Exact == nil || it.Name != r.Exact.Name {
					r.Candidates = append(r.Candidates, k.ref(it))
				}
			}
			out = append(out, r)
		}
		return map[string]any{"household_id": hid, "catalog_size": len(k.items), "results": out}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_item_options",
		Description: "List the icons and item categories (shop sections) available when creating or editing catalog items.",
		Annotations: readOnly("Item icons and categories"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in HouseholdArg) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		cats, err := c.Categories(ctx, hid)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(cats))
		for _, ct := range cats {
			names = append(names, ct.Name)
		}
		return map[string]any{"household_id": hid, "categories": names, "icons": kitchenowl.Icons()}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "update_item",
		Description: "Edit a catalog item: rename it, set its icon or category, or merge a duplicate into it " +
			"(e.g. merge 'туалетка' into 'Туалетная бумага'). Merging deletes the duplicate; confirm with the user first.",
		Annotations: destructive("Update catalog item"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in updateItemIn) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		k, err := loadCatalog(ctx, c, hid)
		if err != nil {
			return nil, err
		}
		target, err := k.findItem(in.Item)
		if err != nil {
			return nil, err
		}
		var u kitchenowl.ItemUpdate
		changed := false
		if n := strings.TrimSpace(in.NewName); n != "" && n != target.Name {
			if other := k.lookup(n); other != nil && other.ID != target.ID {
				return nil, fmt.Errorf("an item named %q already exists; use merge_duplicate instead of renaming", other.Name)
			}
			u.Name, changed = &n, true
		}
		if in.Icon != "" {
			if !kitchenowl.ValidIcon(in.Icon) {
				return nil, fmt.Errorf("unknown icon %q; similar icons: %s (full list: get_item_options)",
					in.Icon, strings.Join(kitchenowl.SuggestIcons(in.Icon, 8), ", "))
			}
			u.Icon, changed = &in.Icon, true
		}
		if in.Category != "" {
			cat, err := k.category(ctx, in.Category)
			if err != nil {
				return nil, err
			}
			u.CategoryID, changed = &cat.ID, true
		}
		var merged string
		if in.MergeDuplicate != "" {
			dup, err := k.findItem(in.MergeDuplicate)
			if err != nil {
				return nil, err
			}
			if dup.ID == target.ID {
				return nil, errors.New("cannot merge an item into itself")
			}
			u.MergeItemID, changed, merged = &dup.ID, true, dup.Name
		}
		if !changed {
			return nil, errors.New("nothing to change: pass new_name, icon, category or merge_duplicate")
		}
		it, err := c.UpdateItem(ctx, target.ID, u)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"item": k.ref(*it), "item_id": it.ID}
		if merged != "" {
			out["merged_and_deleted"] = merged
		}
		return out, nil
	}))
}
