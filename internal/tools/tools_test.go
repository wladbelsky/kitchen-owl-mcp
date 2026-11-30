package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl/kofake"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/tools"
)

type env struct {
	fake    *kofake.Server
	session *mcp.ClientSession
	hid     int
	alice   int
	bob     int
}

func newEnv(t *testing.T, defaultHousehold bool) *env {
	t.Helper()
	f := kofake.New()
	t.Cleanup(f.Close)
	alice := f.AddUser("alice", "pw", "Alice")
	bob := f.AddUser("bob", "pw", "Bob")
	f.AddToken("tok", alice)
	hid := f.AddHousehold("Home", alice, bob)

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	opts := tools.Options{
		Client: func(context.Context, *mcp.CallToolRequest) (*kitchenowl.Client, error) {
			return kitchenowl.New(f.URL, "tok"), nil
		},
		Location: time.UTC,
		Now:      func() time.Time { return time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC) },
	}
	if defaultHousehold {
		opts.DefaultHousehold = hid
	}
	tools.Register(srv, opts)

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &env{fake: f, session: cs, hid: hid, alice: alice, bob: bob}
}

// call invokes a tool and decodes its JSON result into a map. It fails the test on tool errors.
func (e *env) call(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	res, text := e.raw(t, name, args)
	if res.IsError {
		t.Fatalf("%s returned error: %s", name, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: decode %q: %v", name, text, err)
	}
	return out
}

func (e *env) callErr(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	res, text := e.raw(t, name, args)
	if !res.IsError {
		t.Fatalf("%s: expected error, got %s", name, text)
	}
	return text
}

func (e *env) raw(t *testing.T, name string, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := e.session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return res, sb.String()
}

func TestToolList(t *testing.T) {
	e := newEnv(t, false)
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"list_households", "list_recipes", "search_recipes", "get_recipe", "create_recipe", "update_recipe",
		"delete_recipe", "import_recipe_from_url", "list_tags", "list_shopping_lists", "get_shopping_list",
		"add_items_to_shopping_list", "remove_items_from_shopping_list", "add_recipe_to_shopping_list",
		"create_shopping_list", "get_suggested_items", "get_meal_plan", "plan_recipe", "unplan_recipe",
		"get_recipe_suggestions", "list_expenses", "add_expense", "delete_expense", "list_expense_categories",
		"get_expense_balances", "get_expense_overview",
	}
	got := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		got[tl.Name] = tl
	}
	for _, n := range want {
		if got[n] == nil {
			t.Errorf("missing tool %s", n)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d tools, want %d", len(got), len(want))
	}
	// embedded structs must be flattened into the schema
	schema, _ := json.Marshal(got["create_recipe"].InputSchema)
	for _, field := range []string{"household_id", "name", "ingredients", "description", "visibility"} {
		if !strings.Contains(string(schema), `"`+field+`"`) {
			t.Errorf("create_recipe schema lacks %s: %s", field, schema)
		}
	}
	if !got["delete_recipe"].Annotations.ReadOnlyHint && *got["delete_recipe"].Annotations.DestructiveHint != true {
		t.Error("delete_recipe must be destructive")
	}
}

func TestHouseholdResolution(t *testing.T) {
	e := newEnv(t, false)
	out := e.call(t, "list_households", nil)
	if hs := out["households"].([]any); len(hs) != 1 {
		t.Fatalf("households: %v", out)
	}
	// single household is picked automatically
	e.call(t, "list_recipes", nil)

	// with two households the tool must ask for household_id
	h2 := e.fake.AddHousehold("Cottage", e.alice)
	msg := e.callErr(t, "list_recipes", nil)
	if !strings.Contains(msg, "pass household_id") || !strings.Contains(msg, "Cottage") {
		t.Fatalf("unexpected error %q", msg)
	}
	e.call(t, "list_recipes", map[string]any{"household_id": h2})
}

func TestRecipeLifecycle(t *testing.T) {
	e := newEnv(t, true)
	created := e.call(t, "create_recipe", map[string]any{
		"name":        "Pancakes",
		"description": "1. Mix\n2. Fry",
		"ingredients": []any{
			map[string]any{"name": "Flour", "description": "200 g"},
			map[string]any{"name": "Milk", "description": "300 ml"},
			map[string]any{"name": "Syrup", "optional": true},
		},
		"tags":              []any{"breakfast"},
		"prep_time_minutes": 10,
		"yields":            2,
		"visibility":        "private",
	})
	id := int(created["id"].(float64))
	if created["visibility"] != "private" || len(created["ingredients"].([]any)) != 3 {
		t.Fatalf("created: %v", created)
	}

	if out := e.call(t, "search_recipes", map[string]any{"query": "pan"}); len(out["recipes"].([]any)) != 1 {
		t.Fatalf("search: %v", out)
	}
	if out := e.call(t, "list_recipes", map[string]any{"tags": []any{"breakfast"}}); out["count"].(float64) != 1 {
		t.Fatalf("filter: %v", out)
	}
	if out := e.call(t, "list_tags", nil); len(out["tags"].([]any)) != 1 {
		t.Fatalf("tags: %v", out)
	}

	upd := e.call(t, "update_recipe", map[string]any{
		"recipe_id":   id,
		"ingredients": []any{map[string]any{"name": "Flour", "description": "250 g"}},
	})
	if ings := upd["ingredients"].([]any); len(ings) != 1 || ings[0].(map[string]any)["description"] != "250 g" {
		t.Fatalf("update: %v", upd)
	}
	if upd["description"] != "1. Mix\n2. Fry" {
		t.Fatal("description must be preserved on partial update")
	}

	got := e.call(t, "get_recipe", map[string]any{"recipe_id": id})
	if got["name"] != "Pancakes" {
		t.Fatalf("get: %v", got)
	}
	e.call(t, "delete_recipe", map[string]any{"recipe_id": id})
	if msg := e.callErr(t, "get_recipe", map[string]any{"recipe_id": id}); !strings.Contains(msg, "not found") {
		t.Fatalf("expected not found, got %q", msg)
	}
}

func TestRecipeValidation(t *testing.T) {
	e := newEnv(t, true)
	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"name": " "}, "name is required"},
		{map[string]any{"name": "X", "visibility": "secret"}, "visibility must be"},
		{map[string]any{"name": "X", "photo_url": "file:///etc/passwd"}, "photo_url"},
		{map[string]any{"name": "X", "yields": -1}, "negative"},
		{map[string]any{"name": "X", "ingredients": []any{map[string]any{"name": "Egg"}, map[string]any{"name": "egg"}}}, "listed twice"},
	}
	for _, c := range cases {
		if msg := e.callErr(t, "create_recipe", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%v: want %q in %q", c.args, c.want, msg)
		}
	}
	if e.fake.RecipeCount() != 0 {
		t.Fatal("invalid input must not create recipes")
	}
}

func TestImportRecipe(t *testing.T) {
	e := newEnv(t, true)
	e.fake.Scrapes["https://example.com/cake"] = map[string]any{
		"recipe": map[string]any{"name": "Cake", "description": "Bake it", "photo": "https://example.com/cake.jpg", "yields": 8, "time": 60},
		"items": map[string]any{
			"3 eggs":         map[string]any{"id": 1, "name": "Eggs", "description": "3"},
			"1 egg yolk":     map[string]any{"id": 1, "name": "Eggs", "description": "1 yolk"},
			"a pinch of joy": nil,
		},
	}
	preview := e.call(t, "import_recipe_from_url", map[string]any{"url": "https://example.com/cake"})
	if preview["saved"] != false || e.fake.RecipeCount() != 0 {
		t.Fatalf("preview must not save: %v", preview)
	}
	rec := preview["recipe"].(map[string]any)
	if ings := rec["ingredients"].([]any); len(ings) != 2 {
		t.Fatalf("duplicates must be merged: %v", ings)
	}
	saved := e.call(t, "import_recipe_from_url", map[string]any{"url": "https://example.com/cake", "save": true, "extra_tags": []any{"dessert"}})
	r := saved["recipe"].(map[string]any)
	if saved["saved"] != true || r["name"] != "Cake" || r["source"] != "https://example.com/cake" || r["tags"].([]any)[0] != "dessert" {
		t.Fatalf("saved: %v", saved)
	}
	if msg := e.callErr(t, "import_recipe_from_url", map[string]any{"url": "https://unknown.example"}); !strings.Contains(msg, "create_recipe") {
		t.Fatalf("unsupported site hint missing: %q", msg)
	}
	if msg := e.callErr(t, "import_recipe_from_url", map[string]any{"url": "ftp://x"}); !strings.Contains(msg, "http(s)") {
		t.Fatalf("bad url: %q", msg)
	}
}

func TestShoppingList(t *testing.T) {
	e := newEnv(t, true)
	out := e.call(t, "add_items_to_shopping_list", map[string]any{"items": []any{
		map[string]any{"name": "Milk", "description": "2 l"},
		map[string]any{"name": "Bread"},
	}})
	if len(out["added"].([]any)) != 2 {
		t.Fatalf("add: %v", out)
	}
	out = e.call(t, "add_items_to_shopping_list", map[string]any{"items": []any{
		map[string]any{"name": "milk", "description": "3 l"},
		map[string]any{"name": "Bread"},
	}})
	if len(out["updated_description"].([]any)) != 1 || len(out["already_on_list"].([]any)) != 1 {
		t.Fatalf("re-add: %v", out)
	}
	list := e.call(t, "get_shopping_list", nil)
	items := list["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["description"] != "3 l" {
		t.Fatalf("list: %v", list)
	}
	out = e.call(t, "remove_items_from_shopping_list", map[string]any{"names": []any{"MILK", "Caviar"}})
	if len(out["removed"].([]any)) != 1 || out["not_on_list"].([]any)[0] != "Caviar" {
		t.Fatalf("remove: %v", out)
	}
	list = e.call(t, "get_shopping_list", map[string]any{"include_recent": true})
	if len(list["items"].([]any)) != 1 || len(list["recently_removed"].([]any)) != 1 {
		t.Fatalf("after remove: %v", list)
	}
	if out := e.call(t, "get_suggested_items", nil); len(out["suggestions"].([]any)) != 1 {
		t.Fatalf("suggestions: %v", out)
	}

	nl := e.call(t, "create_shopping_list", map[string]any{"name": "Party"})
	lid := nl["list_id"]
	if out := e.call(t, "list_shopping_lists", nil); len(out["shopping_lists"].([]any)) != 2 {
		t.Fatalf("lists: %v", out)
	}
	if msg := e.callErr(t, "get_shopping_list", map[string]any{"list_id": 424242}); !strings.Contains(msg, "not found") {
		t.Fatalf("unknown list: %q", msg)
	}

	r := e.call(t, "create_recipe", map[string]any{"name": "Salad", "ingredients": []any{
		map[string]any{"name": "Lettuce", "description": "1 head"},
		map[string]any{"name": "Croutons", "optional": true},
	}})
	out = e.call(t, "add_recipe_to_shopping_list", map[string]any{"recipe_id": r["id"], "list_id": lid})
	if len(out["added"].([]any)) != 1 || len(out["skipped_optional"].([]any)) != 1 {
		t.Fatalf("recipe->list: %v", out)
	}
	out = e.call(t, "add_recipe_to_shopping_list", map[string]any{"recipe_id": r["id"], "list_id": lid, "include_optional": true})
	if len(out["added"].([]any)) != 2 {
		t.Fatalf("recipe->list optional: %v", out)
	}
}

func TestMealPlanner(t *testing.T) {
	e := newEnv(t, true)
	r := e.call(t, "create_recipe", map[string]any{"name": "Soup"})
	id := r["id"]
	e.call(t, "plan_recipe", map[string]any{"recipe_id": id, "date": "2026-03-02"})
	e.call(t, "plan_recipe", map[string]any{"recipe_id": id, "date": "2026-03-10"})
	e.call(t, "plan_recipe", map[string]any{"recipe_id": id})

	plan := e.call(t, "get_meal_plan", nil)
	meals := plan["meals"].([]any)
	if len(meals) != 3 || plan["today"] != "2026-03-01" {
		t.Fatalf("plan: %v", plan)
	}
	first := meals[0].(map[string]any)
	if first["date"] != "2026-03-02" || first["weekday"] != "Monday" {
		t.Fatalf("first meal: %v", first)
	}
	plan = e.call(t, "get_meal_plan", map[string]any{"from": "2026-03-01", "to": "2026-03-07", "exclude_unscheduled": true})
	if len(plan["meals"].([]any)) != 1 {
		t.Fatalf("filtered plan: %v", plan)
	}
	e.call(t, "unplan_recipe", map[string]any{"recipe_id": id, "date": "2026-03-02"})
	e.call(t, "unplan_recipe", map[string]any{"recipe_id": id})
	if plan = e.call(t, "get_meal_plan", nil); len(plan["meals"].([]any)) != 1 {
		t.Fatalf("after unplan: %v", plan)
	}
	if msg := e.callErr(t, "plan_recipe", map[string]any{"recipe_id": id, "date": "next monday"}); !strings.Contains(msg, "YYYY-MM-DD") {
		t.Fatalf("bad date: %q", msg)
	}
	if out := e.call(t, "get_recipe_suggestions", nil); len(out["recipes"].([]any)) != 1 {
		t.Fatalf("suggestions: %v", out)
	}
}

func TestExpenses(t *testing.T) {
	e := newEnv(t, true)
	e.fake.AddExpenseCategory(e.hid, "Groceries")

	out := e.call(t, "add_expense", map[string]any{"name": "Market", "amount": 30, "category": "groceries", "date": "2026-02-15"})
	if out["paid_by"] != "Alice (@alice)" || len(out["split_between"].([]any)) != 2 {
		t.Fatalf("add default split: %v", out)
	}
	out = e.call(t, "add_expense", map[string]any{"name": "Wine", "amount": 12.345, "paid_by": "bob",
		"paid_for": []any{map[string]any{"member": "Alice", "factor": 2}, map[string]any{"member": "@bob"}}})
	if out["amount"].(float64) != 12.35 {
		t.Fatalf("amount rounding: %v", out)
	}

	bal := e.call(t, "get_expense_balances", nil)
	b := bal["balances"].([]any)
	if len(b) != 2 || bal["currency"] != "EUR" {
		t.Fatalf("balances: %v", bal)
	}

	list := e.call(t, "list_expenses", map[string]any{"include_shares": true})
	es := list["expenses"].([]any)
	if len(es) != 2 {
		t.Fatalf("list: %v", list)
	}
	market := es[1].(map[string]any)
	if market["category"] != "Groceries" || market["date"] != "2026-02-15 12:00" {
		t.Fatalf("market: %v", market)
	}
	if out := e.call(t, "list_expenses", map[string]any{"search": "win"}); len(out["expenses"].([]any)) != 1 {
		t.Fatalf("search: %v", out)
	}

	ov := e.call(t, "get_expense_overview", map[string]any{"frame": "month"})
	periods := ov["periods"].([]any)
	if len(periods) != 1 || periods[0].(map[string]any)["by_category"].(map[string]any)["Groceries"].(float64) != 30 {
		t.Fatalf("overview: %v", ov)
	}
	if out := e.call(t, "list_expense_categories", nil); len(out["categories"].([]any)) != 1 {
		t.Fatalf("categories: %v", out)
	}

	for args, want := range map[string]map[string]any{
		"amount must be":      {"name": "x", "amount": -1},
		"no household member": {"name": "x", "amount": 1, "paid_by": "carol"},
		"no expense category": {"name": "x", "amount": 1, "category": "Fuel"},
		"listed twice":        {"name": "x", "amount": 1, "paid_for": []any{map[string]any{"member": "bob"}, map[string]any{"member": "bob"}}},
	} {
		if msg := e.callErr(t, "add_expense", want); !strings.Contains(msg, args) {
			t.Errorf("want %q in %q", args, msg)
		}
	}
	if msg := e.callErr(t, "get_expense_overview", map[string]any{"frame": "decade"}); !strings.Contains(msg, "frame must be") {
		t.Fatalf("frame: %q", msg)
	}

	id := es[0].(map[string]any)["id"]
	e.call(t, "delete_expense", map[string]any{"expense_id": id})
	if out := e.call(t, "list_expenses", nil); len(out["expenses"].([]any)) != 1 {
		t.Fatalf("after delete: %v", out)
	}
}

func TestUnauthorizedIsExplained(t *testing.T) {
	f := kofake.New()
	defer f.Close()
	srv := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	tools.Register(srv, tools.Options{Client: func(context.Context, *mcp.CallToolRequest) (*kitchenowl.Client, error) {
		return kitchenowl.New(f.URL, "revoked"), nil
	}})
	st, ct := mcp.NewInMemoryTransports()
	ss, _ := srv.Connect(context.Background(), st, nil)
	defer func() { _ = ss.Close() }()
	cs, _ := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	defer func() { _ = cs.Close() }()
	e := &env{session: cs}
	if msg := e.callErr(t, "list_households", nil); !strings.Contains(msg, "reconnect") {
		t.Fatalf("got %q", msg)
	}
}
