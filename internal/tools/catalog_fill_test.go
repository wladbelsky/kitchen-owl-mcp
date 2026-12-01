package tools_test

import (
	"strings"
	"testing"
)

func names(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		out = append(out, x.(map[string]any)["name"].(string))
	}
	return out
}

// KitchenOwl's own default catalog has items without icon or category
// (e.g. "Куриный бульон" = chicken_broth): the agent is told about them.
func TestIncompleteItemsAreReported(t *testing.T) {
	e := newEnv(t, true)
	out := e.call(t, "create_recipe", map[string]any{"name": "Суп", "ingredients": []any{
		map[string]any{"name": "Куриный бульон", "description": "1 л"},
		map[string]any{"name": "Картофель", "description": "3 шт"},
	}})
	if out["saved"] != true {
		t.Fatalf("not saved: %v", out)
	}
	if got := names(out["items_missing_icon_or_category"]); len(got) != 1 || got[0] != "Куриный бульон" {
		t.Fatalf("missing: %v", out)
	}
	if out["catalog_hint"] == nil || out["updated_catalog_items"] != nil {
		t.Fatalf("hint expected, no updates: %v", out)
	}

	out = e.call(t, "add_items_to_shopping_list", map[string]any{"items": []any{map[string]any{"name": "куриный бульон"}}})
	if got := names(out["items_missing_icon_or_category"]); len(got) != 1 || got[0] != "Куриный бульон" {
		t.Fatalf("shopping list must report it too: %v", out)
	}
}

func TestMissingIconAndCategoryAreFilledIn(t *testing.T) {
	e := newEnv(t, true)
	out := e.call(t, "create_recipe", map[string]any{"name": "Суп", "ingredients": []any{
		map[string]any{"name": "Куриный бульон", "description": "1 л", "icon": "can_soup", "category": "консервы"},
	}})
	if out["saved"] != true || out["items_missing_icon_or_category"] != nil || out["catalog_hint"] != nil {
		t.Fatalf("filled item must not be reported: %v", out)
	}
	upd := out["updated_catalog_items"].([]any)[0].(map[string]any)
	if upd["name"] != "Куриный бульон" || upd["icon"] != "can_soup" || upd["category"] != "Консервы" {
		t.Fatalf("updated: %v", out)
	}
	if _, icon := e.fake.ItemByName(e.hid, "Куриный бульон"); icon != "can_soup" {
		t.Fatalf("icon not stored: %q", icon)
	}
	if cat := e.fake.ItemCategory(e.hid, "Куриный бульон"); cat != "Консервы" {
		t.Fatalf("category not stored: %q", cat)
	}
	ing := out["recipe"].(map[string]any)["ingredients"].([]any)[0].(map[string]any)
	if ing["icon"] != "can_soup" {
		t.Fatalf("recipe should show the new icon: %v", ing)
	}
}

func TestExistingIconIsNeverReplaced(t *testing.T) {
	e := newEnv(t, true)
	out := e.call(t, "add_items_to_shopping_list", map[string]any{"items": []any{
		// has both: the given values are ignored, even an invalid icon
		map[string]any{"name": "Молоко", "icon": "no_such_icon", "category": "Овощи"},
		// has a category but no icon: only the icon is filled in
		map[string]any{"name": "Картофель фри", "icon": "french_fries", "category": "Овощи"},
	}})
	if _, icon := e.fake.ItemByName(e.hid, "Молоко"); icon != "milk_carton" {
		t.Fatalf("icon replaced: %q", icon)
	}
	if cat := e.fake.ItemCategory(e.hid, "Молоко"); cat != "Молочные продукты" {
		t.Fatalf("category replaced: %q", cat)
	}
	if _, icon := e.fake.ItemByName(e.hid, "Картофель фри"); icon != "french_fries" {
		t.Fatalf("missing icon not filled: %q", icon)
	}
	if cat := e.fake.ItemCategory(e.hid, "Картофель фри"); cat != "Заморозка" {
		t.Fatalf("category replaced: %q", cat)
	}
	if got := names(out["updated_catalog_items"]); len(got) != 1 || got[0] != "Картофель фри" {
		t.Fatalf("updated: %v", out)
	}
	if out["items_missing_icon_or_category"] != nil {
		t.Fatalf("nothing is incomplete now: %v", out)
	}
}

func TestInvalidFillIconWritesNothing(t *testing.T) {
	e := newEnv(t, true)
	msg := e.callErr(t, "create_recipe", map[string]any{"name": "Суп", "ingredients": []any{
		map[string]any{"name": "Картофель", "description": "3 шт"},
		map[string]any{"name": "Куриный бульон", "icon": "can_sop"},
	}})
	if !strings.Contains(msg, "unknown icon") || !strings.Contains(msg, "can_soup") {
		t.Fatalf("error: %q", msg)
	}
	if e.fake.RecipeCount() != 0 {
		t.Fatal("recipe must not be created")
	}
	for _, r := range e.fake.Requests {
		if strings.HasPrefix(r, "POST /api/item/") {
			t.Fatalf("item must not be updated: %v", e.fake.Requests)
		}
	}
}

func TestImportPreviewReportsIncompleteItems(t *testing.T) {
	e := newEnv(t, true)
	e.fake.Scrapes["https://example.com/soup"] = map[string]any{
		"recipe": map[string]any{"name": "Soup"},
		"items":  map[string]any{"1 l chicken broth": map[string]any{"id": 1, "name": "Куриный бульон", "description": "1 л"}},
	}
	out := e.call(t, "import_recipe_from_url", map[string]any{"url": "https://example.com/soup"})
	if got := names(out["items_missing_icon_or_category"]); len(got) != 1 || got[0] != "Куриный бульон" || out["catalog_hint"] == nil {
		t.Fatalf("preview: %v", out)
	}
}
