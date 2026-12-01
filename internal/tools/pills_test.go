package tools_test

import (
	"fmt"
	"testing"
)

func TestIngredientPills(t *testing.T) {
	e := newEnv(t, true)
	ings := []any{
		map[string]any{"name": "Куриный бульон", "description": "1 л"},
		map[string]any{"name": "Картофель", "description": "3 шт"},
	}
	ok := "1. Залейте @куриный_бульон{500 мл} и добавьте @Картофель.\n2. Долейте остаток @КУРИНЫЙ_БУЛЬОН, посолите."
	out := e.call(t, "create_recipe", map[string]any{"name": "Суп", "description": ok, "ingredients": ings})
	if out["saved"] != true || out["unmatched_ingredient_refs"] != nil || out["ingredient_ref_hint"] != nil {
		t.Fatalf("valid pills must not be reported: %v", out)
	}

	// a space ends the pill, an ingredient not in the recipe stays plain text
	bad := "Залейте @Куриный бульон, добавьте @соль{1 ч. л.} и @соль."
	out = e.call(t, "create_recipe", map[string]any{"name": "Суп 2", "description": bad, "ingredients": ings})
	got := fmt.Sprint(out["unmatched_ingredient_refs"])
	if got != "[@Куриный @соль{1 ч. л.} @соль]" || out["ingredient_ref_hint"] == nil {
		t.Fatalf("unmatched refs: %s (%v)", got, out)
	}

	// update_recipe reports them too
	id := out["recipe"].(map[string]any)["id"]
	out = e.call(t, "update_recipe", map[string]any{"recipe_id": id, "description": "Залейте @куриный_бульон."})
	if out["unmatched_ingredient_refs"] != nil {
		t.Fatalf("fixed description: %v", out)
	}
}
