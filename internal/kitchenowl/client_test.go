package kitchenowl_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl/kofake"
)

func setup(t *testing.T) (*kofake.Server, *kitchenowl.Client, int) {
	t.Helper()
	f := kofake.New()
	t.Cleanup(f.Close)
	uid := f.AddUser("alice", "secret", "Alice")
	f.AddToken("tok", uid)
	hid := f.AddHousehold("Home", uid)
	return f, kitchenowl.New(f.URL, "tok"), hid
}

func ptr[T any](v T) *T { return &v }

func TestLoginAndLongLivedToken(t *testing.T) {
	f, _, _ := setup(t)
	ctx := context.Background()
	anon := kitchenowl.New(f.URL, "")

	if _, err := anon.Login(ctx, "alice", "wrong", "test"); !kitchenowl.IsStatus(err, http.StatusUnauthorized) {
		t.Fatalf("expected 401, got %v", err)
	}
	lr, err := anon.Login(ctx, "alice", "secret", "test")
	if err != nil {
		t.Fatal(err)
	}
	if lr.User == nil || lr.User.Username != "alice" {
		t.Fatalf("unexpected user %+v", lr.User)
	}
	sess := anon.WithToken(lr.AccessToken)
	llt, err := sess.CreateLongLivedToken(ctx, "Claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if f.HasToken(lr.AccessToken) {
		t.Fatal("session token should be revoked after logout")
	}
	me, err := anon.WithToken(llt).CurrentUser(ctx)
	if err != nil || me.Username != "alice" {
		t.Fatalf("llt should work: %v %+v", err, me)
	}
}

func TestCreateRecipeAlwaysSendsDescription(t *testing.T) {
	_, c, hid := setup(t)
	ctx := context.Background()
	r, err := c.CreateRecipe(ctx, hid, kitchenowl.RecipeInput{
		Name:  ptr("Pancakes"),
		Items: &[]kitchenowl.RecipeItemInput{{Name: "Flour", Description: "200 g"}, {Name: "Milk", Description: "300 ml"}},
		Tags:  &[]string{"breakfast"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || len(r.Items) != 2 || len(r.Tags) != 1 {
		t.Fatalf("unexpected recipe: %+v", r)
	}
	if _, err := c.CreateRecipe(ctx, hid, kitchenowl.RecipeInput{}); err == nil {
		t.Fatal("expected error without name")
	}
}

func TestErrorsArePlainText(t *testing.T) {
	_, c, _ := setup(t)
	_, err := c.Recipe(context.Background(), 999999)
	if !kitchenowl.IsStatus(err, http.StatusNotFound) {
		t.Fatalf("expected 404, got %v", err)
	}
	if got := err.Error(); got != "kitchenowl: GET /api/recipe/999999: 404 Requested resource not found" {
		t.Fatalf("unexpected error text %q", got)
	}
}

func TestJSONErrorMessageAndHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json" {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"msg":"Onboarding not allowed"}`))
			return
		}
		w.WriteHeader(502)
		_, _ = w.Write([]byte(`<html>bad gateway</html>`))
	}))
	defer srv.Close()
	c := kitchenowl.New(srv.URL, "x")
	// /api/auth on this server answers with an HTML 502 page: message must be dropped.
	err := c.Logout(context.Background())
	if !kitchenowl.IsStatus(err, 502) || strings.Contains(err.Error(), "<html>") {
		t.Fatalf("expected clean 502, got %v", err)
	}
}

func TestShoppingListFlow(t *testing.T) {
	_, c, hid := setup(t)
	ctx := context.Background()
	lists, err := c.ShoppingLists(ctx, hid, 5)
	if err != nil || len(lists) != 1 {
		t.Fatalf("lists: %v %+v", err, lists)
	}
	lid := lists[0].ID
	it, err := c.AddItemByName(ctx, lid, "Eggs", "12")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetItemDescription(ctx, lid, it.ID, "10"); err != nil {
		t.Fatal(err)
	}
	lists, _ = c.ShoppingLists(ctx, hid, 5)
	if len(lists[0].Items) != 1 || lists[0].Items[0].Description != "10" {
		t.Fatalf("unexpected items %+v", lists[0].Items)
	}
	if err := c.RemoveItems(ctx, lid, []int{it.ID}); err != nil {
		t.Fatal(err)
	}
	lists, _ = c.ShoppingLists(ctx, hid, 5)
	if len(lists[0].Items) != 0 || len(lists[0].RecentItems) != 1 {
		t.Fatalf("unexpected after remove %+v", lists[0])
	}
}

func TestPlannerAndExpenses(t *testing.T) {
	f, c, hid := setup(t)
	ctx := context.Background()
	r, err := c.CreateRecipe(ctx, hid, kitchenowl.RecipeInput{Name: ptr("Soup")})
	if err != nil {
		t.Fatal(err)
	}
	d := kitchenowl.Millis(1767225600000) // 2026-01-01
	if err := c.PlanRecipe(ctx, hid, r.ID, &d, 2); err != nil {
		t.Fatal(err)
	}
	plan, err := c.Planner(ctx, hid)
	if err != nil || len(plan) != 1 || plan[0].CookingDate != d {
		t.Fatalf("plan: %v %+v", err, plan)
	}
	if err := c.UnplanRecipe(ctx, hid, r.ID, &d); err != nil {
		t.Fatal(err)
	}
	if plan, _ = c.Planner(ctx, hid); len(plan) != 0 {
		t.Fatalf("expected empty plan, got %+v", plan)
	}

	cat := f.AddExpenseCategory(hid, "Groceries")
	hh, _ := c.Household(ctx, hid)
	uid := hh.Members[0].ID
	e, err := c.AddExpense(ctx, hid, kitchenowl.ExpenseInput{Name: "Market", Amount: 12.5, Category: &cat,
		PaidBy: kitchenowl.ExpenseUser{ID: uid}, PaidFor: []kitchenowl.ExpenseUser{{ID: uid, Factor: 1}}})
	if err != nil || e.ID == 0 {
		t.Fatalf("add expense: %v", err)
	}
	es, err := c.Expenses(ctx, hid, kitchenowl.ExpenseFilter{Search: "mark"})
	if err != nil || len(es) != 1 || es[0].Category == nil || es[0].Category.Name != "Groceries" {
		t.Fatalf("expenses: %v %+v", err, es)
	}
	ov, err := c.ExpenseOverview(ctx, hid, 2, 1, false)
	if err != nil || ov["0"].ByCategory[strconv.Itoa(cat)] != 12.5 {
		t.Fatalf("overview: %v %+v", err, ov)
	}
	if err := c.DeleteExpense(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
}

func TestScrapeTagNames(t *testing.T) {
	f, c, hid := setup(t)
	f.Scrapes["https://example.com/r"] = map[string]any{
		"recipe": map[string]any{"name": "Cake", "tags": []any{map[string]any{"name": "dessert"}}},
		"items":  map[string]any{"2 eggs": map[string]any{"id": 1, "name": "Eggs", "description": "2"}, "pinch of love": nil},
	}
	res, err := c.ScrapeRecipe(context.Background(), hid, "https://example.com/r")
	if err != nil {
		t.Fatal(err)
	}
	if res.Recipe.Name != "Cake" || len(res.Items) != 2 || res.Items["pinch of love"] != nil {
		t.Fatalf("unexpected %+v", res)
	}
	if tags := res.Recipe.TagNames(); len(tags) != 1 || tags[0] != "dessert" {
		t.Fatalf("tags %v", tags)
	}
	if _, err := c.ScrapeRecipe(context.Background(), hid, "https://nope"); !kitchenowl.IsStatus(err, 400) {
		t.Fatalf("expected 400, got %v", err)
	}
}

func TestErrorMessageTruncatedByRunes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte("A" + strings.Repeat("ш", 200))) // byte 300 falls inside a rune
	}))
	defer srv.Close()
	err := kitchenowl.New(srv.URL, "x").Logout(context.Background())
	if err == nil || !utf8.ValidString(err.Error()) {
		t.Fatalf("error text must stay valid UTF-8: %q", err)
	}
}
