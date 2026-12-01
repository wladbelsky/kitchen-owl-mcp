package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

type listItemOut struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
}

func toListItems(its []kitchenowl.Item) []listItemOut {
	out := make([]listItemOut, 0, len(its))
	for _, it := range its {
		o := listItemOut{ID: it.ID, Name: it.Name, Description: it.Description}
		if it.Category != nil {
			o.Category = it.Category.Name
		}
		out = append(out, o)
	}
	return out
}

// ListArg selects a shopping list.
type ListArg struct {
	HouseholdArg
	ListID int `json:"list_id,omitempty" jsonschema:"shopping list id; defaults to the household's default (first) list"`
}

// resolveList loads the household's lists and picks the requested (or default) one.
func (t *toolset) resolveList(ctx context.Context, c *kitchenowl.Client, a ListArg, recent int) (int, *kitchenowl.ShoppingList, error) {
	hid, err := t.household(ctx, c, a.HouseholdID)
	if err != nil {
		return 0, nil, err
	}
	lists, err := c.ShoppingLists(ctx, hid, recent)
	if err != nil {
		return 0, nil, err
	}
	if len(lists) == 0 {
		return 0, nil, errors.New("this household has no shopping lists")
	}
	if a.ListID == 0 {
		return hid, &lists[0], nil
	}
	for i := range lists {
		if lists[i].ID == a.ListID {
			return hid, &lists[i], nil
		}
	}
	return 0, nil, fmt.Errorf("shopping list %d not found in household %d; use list_shopping_lists", a.ListID, hid)
}

type newItem struct {
	ItemSpec
	Description string `json:"description,omitempty" jsonschema:"quantity or note, e.g. '2 l', 'lactose free'"`
}

type addItemsIn struct {
	ListArg
	Items []newItem `json:"items" jsonschema:"items to add"`
}

type removeItemsIn struct {
	ListArg
	Names   []string `json:"names,omitempty" jsonschema:"names of items to remove / tick off (case-insensitive)"`
	ItemIDs []int    `json:"item_ids,omitempty" jsonschema:"ids of items to remove / tick off"`
}

type addRecipeToListIn struct {
	ListArg
	RecipeID        int  `json:"recipe_id" jsonschema:"recipe whose ingredients should be added"`
	IncludeOptional bool `json:"include_optional,omitempty" jsonschema:"also add ingredients marked optional"`
}

type createListIn struct {
	HouseholdArg
	Name string `json:"name" jsonschema:"name of the new shopping list"`
}

type getListIn struct {
	ListArg
	IncludeRecent bool `json:"include_recent,omitempty" jsonschema:"also return recently removed (bought) items"`
}

func (t *toolset) registerShopping(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_shopping_lists",
		Description: "List shopping lists of a household with their item counts.",
		Annotations: readOnly("List shopping lists"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in HouseholdArg) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		lists, err := c.ShoppingLists(ctx, hid, 1)
		if err != nil {
			return nil, err
		}
		type out struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			Items   int    `json:"item_count"`
			Default bool   `json:"default,omitempty"`
		}
		res := make([]out, 0, len(lists))
		for i, l := range lists {
			res = append(res, out{ID: l.ID, Name: l.Name, Items: len(l.Items), Default: i == 0})
		}
		return map[string]any{"household_id": hid, "shopping_lists": res}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_shopping_list",
		Description: "Show the items currently on a shopping list (defaults to the household's default list).",
		Annotations: readOnly("Get shopping list"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in getListIn) (any, error) {
		recent := 0
		if in.IncludeRecent {
			recent = 20
		}
		hid, l, err := t.resolveList(ctx, c, in.ListArg, recent)
		if err != nil {
			return nil, err
		}
		res := map[string]any{"household_id": hid, "list_id": l.ID, "name": l.Name, "items": toListItems(l.Items)}
		if in.IncludeRecent {
			res["recently_removed"] = toListItems(l.RecentItems)
		}
		return res, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "add_items_to_shopping_list",
		Description: "Add items to a shopping list (default list unless list_id is given). Names must be catalog items " +
			"of the household (in its language, with icons), e.g. 'Картофель' rather than 'картошка'. " +
			"Names not found in the catalog are NOT added; they come back in needs_choice with similar catalog " +
			"items: retry with a candidate's exact name, or with new_item=true and an icon to create a new item. " +
			"icon/category on an existing item only fill in what it lacks. " +
			"Items already on the list get their description updated when a new one is given.",
		Annotations: write("Add items to shopping list", true),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in addItemsIn) (any, error) {
		if len(in.Items) == 0 {
			return nil, errors.New("items must not be empty")
		}
		hid, l, err := t.resolveList(ctx, c, in.ListArg, 0)
		if err != nil {
			return nil, err
		}
		k, err := loadCatalog(ctx, c, hid)
		if err != nil {
			return nil, err
		}
		// pass 1: resolve everything; invalid icons/categories abort before any write
		res := make([]resolution, len(in.Items))
		for i, ni := range in.Items {
			if strings.TrimSpace(ni.Name) == "" {
				return nil, errors.New("every item needs a name")
			}
			if res[i], err = k.resolve(ctx, ni.ItemSpec); err != nil {
				return nil, err
			}
		}
		// pass 2: write
		onList := map[int]kitchenowl.Item{}
		for _, it := range l.Items {
			onList[it.ID] = it
		}
		added, updated, unchanged := []string{}, []string{}, []string{}
		notes := &catalogNotes{}
		needs := []choice{}
		for i, ni := range in.Items {
			r, desc := res[i], strings.TrimSpace(ni.Description)
			if r.choice != nil {
				needs = append(needs, *r.choice)
				continue
			}
			item := r.item
			switch {
			case r.create:
				if item = k.lookup(ni.Name); item == nil { // may have been created by an earlier entry
					if item, err = k.create(ctx, ni.ItemSpec); err != nil {
						return nil, err
					}
					notes.created = append(notes.created, k.ref(*item))
				}
			case r.fill != nil && !notes.seen[item.ID]:
				if item, err = k.fill(ctx, item, r.fill); err != nil {
					return nil, err
				}
				notes.filled = append(notes.filled, k.ref(*item))
			}
			notes.used(k, *item)
			if existing, ok := onList[item.ID]; ok {
				if desc != "" && desc != existing.Description {
					if err := c.SetItemDescription(ctx, l.ID, item.ID, desc); err != nil {
						return nil, err
					}
					existing.Description = desc
					onList[item.ID] = existing
					updated = append(updated, item.Name)
				} else {
					unchanged = append(unchanged, item.Name)
				}
				continue
			}
			// add by the canonical catalog name: unlike adding by id, this records
			// history, which KitchenOwl uses for suggestions
			if _, err := c.AddItemByName(ctx, l.ID, item.Name, desc); err != nil {
				return nil, err
			}
			onList[item.ID] = kitchenowl.Item{ID: item.ID, Name: item.Name, Description: desc}
			added = append(added, item.Name)
		}
		out := map[string]any{"list_id": l.ID, "list": l.Name, "added": added, "updated_description": updated, "already_on_list": unchanged}
		notes.apply(out)
		if len(needs) > 0 {
			out["needs_choice"] = needs
			out["hint"] = choiceHint
		}
		return out, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "remove_items_from_shopping_list",
		Description: "Remove (tick off as bought) items from a shopping list by name or id.",
		Annotations: write("Remove items from shopping list", true),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in removeItemsIn) (any, error) {
		if len(in.Names) == 0 && len(in.ItemIDs) == 0 {
			return nil, errors.New("pass names or item_ids")
		}
		_, l, err := t.resolveList(ctx, c, in.ListArg, 0)
		if err != nil {
			return nil, err
		}
		byName, byID := map[string]kitchenowl.Item{}, map[int]kitchenowl.Item{}
		for _, it := range l.Items {
			byName[normalize(it.Name)] = it
			byID[it.ID] = it
		}
		ids := []int{}
		seen := map[int]bool{}
		var removed, notFound []string
		take := func(it kitchenowl.Item) {
			if !seen[it.ID] {
				seen[it.ID] = true
				ids = append(ids, it.ID)
				removed = append(removed, it.Name)
			}
		}
		for _, n := range in.Names {
			if it, ok := byName[normalize(n)]; ok {
				take(it)
			} else {
				notFound = append(notFound, n)
			}
		}
		for _, id := range in.ItemIDs {
			if it, ok := byID[id]; ok {
				take(it)
			} else {
				notFound = append(notFound, fmt.Sprintf("id %d", id))
			}
		}
		if len(ids) > 0 {
			if err := c.RemoveItems(ctx, l.ID, ids); err != nil {
				return nil, err
			}
		}
		return map[string]any{"list_id": l.ID, "removed": removed, "not_on_list": notFound}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "add_recipe_to_shopping_list",
		Description: "Add a recipe's ingredients (with quantities) to a shopping list. Optional ingredients are skipped unless include_optional is true.",
		Annotations: write("Add recipe ingredients to shopping list", false),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in addRecipeToListIn) (any, error) {
		r, err := c.Recipe(ctx, in.RecipeID)
		if err != nil {
			return nil, err
		}
		if in.HouseholdID == 0 {
			in.HouseholdID = r.HouseholdID
		}
		_, l, err := t.resolveList(ctx, c, in.ListArg, 0)
		if err != nil {
			return nil, err
		}
		var refs []kitchenowl.RecipeItemRef
		var names, skipped []string
		for _, it := range r.Items {
			if it.Optional && !in.IncludeOptional {
				skipped = append(skipped, it.Name)
				continue
			}
			refs = append(refs, kitchenowl.RecipeItemRef{ID: it.ID, Name: it.Name, Description: it.Description, Optional: it.Optional})
			names = append(names, it.Name)
		}
		if len(refs) > 0 {
			if err := c.AddRecipeItems(ctx, l.ID, refs); err != nil {
				return nil, err
			}
		}
		return map[string]any{"list_id": l.ID, "list": l.Name, "recipe": r.Name, "added": names, "skipped_optional": skipped}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "create_shopping_list",
		Description: "Create a new shopping list in a household.",
		Annotations: write("Create shopping list", false),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in createListIn) (any, error) {
		name := strings.TrimSpace(in.Name)
		if name == "" {
			return nil, errors.New("name is required")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		l, err := c.CreateShoppingList(ctx, hid, name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "list_id": l.ID, "name": l.Name}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_suggested_items",
		Description: "Items KitchenOwl suggests for a shopping list based on purchase history.",
		Annotations: readOnly("Suggested shopping items"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in ListArg) (any, error) {
		_, l, err := t.resolveList(ctx, c, in, 0)
		if err != nil {
			return nil, err
		}
		its, err := c.SuggestedItems(ctx, l.ID)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(its))
		for _, it := range its {
			names = append(names, it.Name)
		}
		return map[string]any{"list_id": l.ID, "suggestions": names}, nil
	}))
}
