//go:build e2e

// Package e2e runs the MCP server against a real KitchenOwl instance.
//
//	docker compose -f deploy/docker-compose.e2e.yml up -d
//	KITCHENOWL_E2E_URL=http://localhost:18081 go test -tags=e2e -v ./e2e/...
package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/config"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/server"
)

const (
	adminUser = "e2e-admin"
	adminPass = "e2e-password"
	apiToken  = "e2e-static-token-e2e-static-token-e2e"
)

func baseURL() string {
	if u := os.Getenv("KITCHENOWL_E2E_URL"); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "http://localhost:18081"
}

func doJSON(t *testing.T, method, u, token string, body any, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, u, r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: %v", method, u, err)
		}
	}
	return resp.StatusCode
}

// bootstrap waits for KitchenOwl, creates the admin user (onboarding) and a
// household, and returns a long-lived token plus the household id.
func bootstrap(t *testing.T) (string, int) {
	t.Helper()
	ko := kitchenowl.New(baseURL(), "")
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if _, err := ko.Health(context.Background()); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("KitchenOwl at %s not healthy: %v", baseURL(), err)
		}
		time.Sleep(2 * time.Second)
	}
	var tokens struct {
		AccessToken string `json:"access_token"`
	}
	code := doJSON(t, http.MethodPost, baseURL()+"/api/onboarding", "",
		map[string]string{"username": adminUser, "name": "E2E Admin", "password": adminPass}, &tokens)
	if code != 200 {
		lr, err := ko.Login(context.Background(), adminUser, adminPass, "e2e")
		if err != nil {
			t.Fatalf("onboarding returned %d and login failed: %v", code, err)
		}
		tokens.AccessToken = lr.AccessToken
	}
	sess := ko.WithToken(tokens.AccessToken)
	llt, err := sess.CreateLongLivedToken(context.Background(), "e2e static")
	if err != nil {
		t.Fatal(err)
	}
	hs, err := sess.Households(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	hid := 0
	if len(hs) > 0 {
		hid = hs[0].ID
	} else {
		var h struct {
			ID int `json:"id"`
		}
		if code := doJSON(t, http.MethodPost, baseURL()+"/api/household", tokens.AccessToken, map[string]any{"name": "E2E Home"}, &h); code != 200 {
			t.Fatalf("create household: %d", code)
		}
		hid = h.ID
	}
	// an expense category to exercise category lookup
	doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/household/%d/expense/categories", baseURL(), hid), tokens.AccessToken,
		map[string]any{"name": "Groceries", "color": nil}, nil) // upstream 500s without "color"
	return llt, hid
}

type app struct {
	web *httptest.Server
	srv *server.Server
}

func startServer(t *testing.T, llt string) *app {
	t.Helper()
	var h http.Handler
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(web.Close)
	cfg := &config.Config{
		Mode: config.ModeHTTP, KitchenOwlURL: baseURL(), KitchenOwlToken: llt, APIToken: apiToken,
		PublicURL: web.URL, OAuthEnabled: true, SecretKey: "e2e-secret-key-e2e-secret-key-e2e-secret",
		DatabaseURL: "sqlite::memory:", AllowedRedirectHosts: config.DefaultRedirectHosts,
		AccessTokenTTL: time.Hour, RefreshTokenTTL: 24 * time.Hour,
	}
	srv, err := server.New(context.Background(), cfg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})), "e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h = srv.Handler()
	return &app{web: web, srv: srv}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

type session struct{ cs *mcp.ClientSession }

func connect(t *testing.T, a *app, token string) *session {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: a.web.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil).Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &session{cs: cs}
}

func (s *session) call(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := s.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		t.Fatalf("%s(%v) failed: %s", name, args, text)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("%s: %v in %s", name, err, text)
	}
	return m
}

func TestEndToEnd(t *testing.T) {
	llt, hid := bootstrap(t)
	a := startServer(t, llt)
	s := connect(t, a, apiToken)
	suffix := fmt.Sprint(time.Now().UnixNano())
	h := map[string]any{"household_id": hid}
	with := func(m map[string]any) map[string]any {
		for k, v := range h {
			m[k] = v
		}
		return m
	}

	t.Run("recipes", func(t *testing.T) {
		name := "E2E Pancakes " + suffix
		r := s.call(t, "create_recipe", with(map[string]any{
			"name": name, "description": "1. Mix\n2. Fry",
			"ingredients": []any{
				// this household has no language, so its catalog starts empty: create items explicitly
				map[string]any{"name": "Flour", "description": "200 g", "new_item": true, "icon": "flour"},
				map[string]any{"name": "Milk", "description": "300 ml", "new_item": true, "icon": "milk_carton"},
				map[string]any{"name": "Maple syrup", "optional": true, "new_item": true, "icon": "honey"},
			},
			"tags": []any{"e2e", "breakfast"}, "prep_time_minutes": 5, "cook_time_minutes": 15, "time_minutes": 20, "yields": 2,
		}))["recipe"].(map[string]any)
		id := r["id"]
		if len(r["ingredients"].([]any)) != 3 || len(r["tags"].([]any)) != 2 || r["yields"].(float64) != 2 {
			t.Fatalf("create: %v", r)
		}
		got := s.call(t, "get_recipe", map[string]any{"recipe_id": id})
		if got["description"] != "1. Mix\n2. Fry" || got["prep_time_minutes"].(float64) != 5 {
			t.Fatalf("get: %v", got)
		}
		upd := s.call(t, "update_recipe", map[string]any{"recipe_id": id, "ingredients": []any{
			map[string]any{"name": "flour", "description": "250 g"},
			map[string]any{"name": "Eggs", "description": "2", "new_item": true, "icon": "eggs"},
		}, "tags": []any{"e2e"}})["recipe"].(map[string]any)
		if len(upd["ingredients"].([]any)) != 2 || len(upd["tags"].([]any)) != 1 || upd["description"] != "1. Mix\n2. Fry" {
			t.Fatalf("update: %v", upd)
		}
		if res := s.call(t, "search_recipes", with(map[string]any{"query": "Pancakes " + suffix})); len(res["recipes"].([]any)) == 0 {
			t.Fatalf("search: %v", res)
		}
		if res := s.call(t, "list_recipes", with(map[string]any{"tags": []any{"e2e"}})); res["count"].(float64) < 1 {
			t.Fatalf("filter: %v", res)
		}
		if res := s.call(t, "list_tags", h); len(res["tags"].([]any)) == 0 {
			t.Fatalf("tags: %v", res)
		}

		t.Run("shopping", func(t *testing.T) {
			add := s.call(t, "add_items_to_shopping_list", with(map[string]any{"items": []any{
				map[string]any{"name": "E2E Bread " + suffix, "description": "1 loaf", "new_item": true, "icon": "bread"},
			}}))
			if len(add["added"].([]any)) != 1 {
				t.Fatalf("add: %v", add)
			}
			s.call(t, "add_recipe_to_shopping_list", with(map[string]any{"recipe_id": id}))
			list := s.call(t, "get_shopping_list", h)
			names := fmt.Sprint(list["items"])
			for _, want := range []string{"E2E Bread " + suffix, "Flour", "Eggs"} {
				if !strings.Contains(names, want) {
					t.Fatalf("%q missing from %s", want, names)
				}
			}
			rm := s.call(t, "remove_items_from_shopping_list", with(map[string]any{"names": []any{"E2E Bread " + suffix, "Flour", "Eggs"}}))
			if len(rm["removed"].([]any)) != 3 {
				t.Fatalf("remove: %v", rm)
			}
			list = s.call(t, "get_shopping_list", with(map[string]any{"include_recent": true}))
			if strings.Contains(fmt.Sprint(list["items"]), "E2E Bread "+suffix) || !strings.Contains(fmt.Sprint(list["recently_removed"]), "E2E Bread") {
				t.Fatalf("after remove: %v", list)
			}
			s.call(t, "get_suggested_items", h)
			nl := s.call(t, "create_shopping_list", with(map[string]any{"name": "E2E list " + suffix}))
			if nl["list_id"] == nil {
				t.Fatalf("create list: %v", nl)
			}
			if res := s.call(t, "list_shopping_lists", h); len(res["shopping_lists"].([]any)) < 2 {
				t.Fatalf("lists: %v", res)
			}
		})

		t.Run("planner", func(t *testing.T) {
			date := time.Now().AddDate(0, 0, 3).Format("2006-01-02")
			s.call(t, "plan_recipe", with(map[string]any{"recipe_id": id, "date": date, "yields": 4}))
			plan := s.call(t, "get_meal_plan", with(map[string]any{"from": date, "to": date}))
			meals := plan["meals"].([]any)
			if len(meals) != 1 || meals[0].(map[string]any)["date"] != date || meals[0].(map[string]any)["yields"].(float64) != 4 {
				t.Fatalf("plan: %v", plan)
			}
			if got := s.call(t, "get_recipe", map[string]any{"recipe_id": id}); !strings.Contains(fmt.Sprint(got["planned_dates"]), date) {
				t.Fatalf("planned_dates: %v", got)
			}
			s.call(t, "unplan_recipe", with(map[string]any{"recipe_id": id, "date": date}))
			if plan = s.call(t, "get_meal_plan", with(map[string]any{"from": date, "to": date})); len(plan["meals"].([]any)) != 0 {
				t.Fatalf("unplan: %v", plan)
			}
			s.call(t, "get_recipe_suggestions", h)
		})

		s.call(t, "delete_recipe", map[string]any{"recipe_id": id})
	})

	t.Run("expenses", func(t *testing.T) {
		name := "E2E market " + suffix
		e := s.call(t, "add_expense", with(map[string]any{"name": name, "amount": 42.5, "category": "groceries", "date": time.Now().Format("2006-01-02")}))
		id := e["expense_id"]
		list := s.call(t, "list_expenses", with(map[string]any{"search": name, "include_shares": true}))
		es := list["expenses"].([]any)
		if len(es) != 1 || es[0].(map[string]any)["category"] != "Groceries" || es[0].(map[string]any)["amount"].(float64) != 42.5 {
			t.Fatalf("list: %v", list)
		}
		from := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
		if res := s.call(t, "list_expenses", with(map[string]any{"search": name, "from": from, "to": time.Now().Format("2006-01-02")})); len(res["expenses"].([]any)) != 1 {
			t.Fatalf("date filter: %v", res)
		}
		if res := s.call(t, "list_expenses", with(map[string]any{"search": name, "to": from})); len(res["expenses"].([]any)) != 0 {
			t.Fatalf("date filter excludes: %v", res)
		}
		s.call(t, "get_expense_balances", h)
		if ov := s.call(t, "get_expense_overview", with(map[string]any{"frame": "month", "periods": 1})); !strings.Contains(fmt.Sprint(ov), "Groceries") {
			t.Fatalf("overview: %v", ov)
		}
		s.call(t, "list_expense_categories", h)
		s.call(t, "delete_expense", map[string]any{"expense_id": id})
	})

	t.Run("oauth", func(t *testing.T) {
		token := oauthLogin(t, a)
		os := connect(t, a, token)
		if res := os.call(t, "list_households", nil); !strings.Contains(fmt.Sprint(res), fmt.Sprint(hid)) {
			t.Fatalf("households: %v", res)
		}
		sess, err := a.srv.OAuth().VerifyAccessToken(context.Background(), token)
		if err != nil {
			t.Fatal(err)
		}
		koClient := kitchenowl.New(baseURL(), sess.KitchenOwlToken)
		if _, err := koClient.CurrentUser(context.Background()); err != nil {
			t.Fatalf("created long-lived token must work: %v", err)
		}
		resp, _ := http.PostForm(a.web.URL+"/oauth/revoke", url.Values{"token": {token}, "client_id": {sess.ClientID}})
		if resp.StatusCode != 200 {
			t.Fatalf("revoke: %d", resp.StatusCode)
		}
		if _, err := koClient.CurrentUser(context.Background()); !kitchenowl.IsStatus(err, 401) {
			t.Fatalf("long-lived token must be revoked upstream, got %v", err)
		}
	})
}

// oauthLogin performs the full browser-less OAuth dance and returns an access token.
func oauthLogin(t *testing.T, a *app) string {
	t.Helper()
	nr := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	redirect := "http://127.0.0.1:9999/callback"
	resp, err := http.Post(a.web.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"e2e","redirect_uris":["`+redirect+`"],"token_endpoint_auth_method":"none"}`))
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("register: %v", err)
	}
	var reg map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	clientID := reg["client_id"].(string)

	verifier := strings.Repeat("e2e-verifier-", 5)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	params := url.Values{"client_id": {clientID}, "redirect_uri": {redirect}, "state": {"st"}, "code_challenge": {challenge}, "resource": {a.web.URL + "/mcp"}}
	q := url.Values{"response_type": {"code"}, "code_challenge_method": {"S256"}}
	for k, v := range params {
		q[k] = v
	}
	resp, err = nr.Get(a.web.URL + "/oauth/authorize?" + q.Encode())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("authorize: %v %d", err, resp.StatusCode)
	}
	page, _ := io.ReadAll(resp.Body)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page)[1]
	form := url.Values{"csrf": {string(csrf)}, "mode": {"password"}, "username": {adminUser}, "password": {adminPass}, "action": {"approve"}}
	for k, v := range params {
		form[k] = v
	}
	req, _ := http.NewRequest(http.MethodPost, a.web.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range resp.Cookies() {
		req.AddCookie(c)
	}
	resp, err = nr.Do(req)
	if err != nil || resp.StatusCode != 302 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("login: %v %d %s", err, resp.StatusCode, b)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	resp, err = http.PostForm(a.web.URL+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"client_id": {clientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("token: %v %d", err, resp.StatusCode)
	}
	var tok map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	return tok["access_token"].(string)
}

// TestCatalogRussian checks catalog matching against KitchenOwl's real Russian
// default items (imported asynchronously when a household is created with a language).
func TestCatalogRussian(t *testing.T) {
	llt, _ := bootstrap(t)
	a := startServer(t, llt)
	s := connect(t, a, apiToken)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())

	var hh struct {
		ID int `json:"id"`
	}
	if code := doJSON(t, http.MethodPost, baseURL()+"/api/household", llt, map[string]any{"name": "E2E RU " + suffix, "language": "ru"}, &hh); code != 200 {
		t.Fatalf("create household: %d", code)
	}
	ko := kitchenowl.New(baseURL(), llt)
	items := func() []kitchenowl.Item {
		its, err := ko.Items(ctx, hh.ID)
		if err != nil {
			t.Fatal(err)
		}
		return its
	}
	deadline := time.Now().Add(90 * time.Second)
	for len(items()) < 500 {
		if time.Now().After(deadline) {
			t.Fatalf("default catalog was not imported (%d items)", len(items()))
		}
		time.Sleep(time.Second)
	}
	findItem := func(name string) *kitchenowl.Item {
		for _, it := range items() {
			if it.Name == name {
				return &it
			}
		}
		return nil
	}
	h := map[string]any{"household_id": hh.ID}
	with := func(m map[string]any) map[string]any {
		m["household_id"] = hh.ID
		return m
	}

	// colloquial name -> candidates, nothing created
	out := s.call(t, "add_items_to_shopping_list", with(map[string]any{"items": []any{map[string]any{"name": "картошка"}}}))
	needs := out["needs_choice"].([]any)
	if len(needs) != 1 || len(out["added"].([]any)) != 0 {
		t.Fatalf("expected needs_choice: %v", out)
	}
	first := needs[0].(map[string]any)["candidates"].([]any)[0].(map[string]any)
	if first["name"] != "Картофель" || first["icon"] != "potato" {
		t.Fatalf("best candidate: %v", needs)
	}
	if findItem("картошка") != nil {
		t.Fatal("unresolved name must not create an item")
	}

	// retry with the catalog name: existing item, no new one
	before := len(items())
	out = s.call(t, "add_items_to_shopping_list", with(map[string]any{"items": []any{
		map[string]any{"name": "Картофель", "description": "2 кг"},
		map[string]any{"name": "молоко"},
	}}))
	if len(out["added"].([]any)) != 2 || out["created_catalog_items"] != nil || len(items()) != before {
		t.Fatalf("retry: %v", out)
	}
	list := s.call(t, "get_shopping_list", h)
	if !strings.Contains(fmt.Sprint(list["items"]), "Картофель") || !strings.Contains(fmt.Sprint(list["items"]), "Молоко") {
		t.Fatalf("list: %v", list)
	}

	// search + options
	res := s.call(t, "search_items", with(map[string]any{"queries": []any{"картошка", "Яйца"}}))
	rs := res["results"].([]any)
	if !strings.Contains(fmt.Sprint(rs[0]), "Картофель") || rs[1].(map[string]any)["exact"] == nil {
		t.Fatalf("search_items: %v", res)
	}
	opts := s.call(t, "get_item_options", h)
	cats := opts["categories"].([]any)
	if len(cats) == 0 {
		t.Fatalf("categories: %v", opts)
	}

	// new item with icon and category
	newName := "Е2Е сыр " + suffix
	out = s.call(t, "add_items_to_shopping_list", with(map[string]any{"items": []any{
		map[string]any{"name": newName, "new_item": true, "icon": "cheese", "category": cats[0]},
	}}))
	if len(out["created_catalog_items"].([]any)) != 1 {
		t.Fatalf("create: %v", out)
	}
	if it := findItem(newName); it == nil || it.Icon != "cheese" || it.Category == nil {
		t.Fatalf("created item not stored with icon/category: %+v", it)
	}

	// merge a duplicate into the catalog item
	s.call(t, "add_items_to_shopping_list", with(map[string]any{"items": []any{map[string]any{"name": "картошка", "new_item": true}}}))
	if findItem("картошка") == nil {
		t.Fatal("duplicate should exist before merge")
	}
	out = s.call(t, "update_item", with(map[string]any{"item": "Картофель", "merge_duplicate": "картошка"}))
	if out["merged_and_deleted"] != "картошка" || findItem("картошка") != nil {
		t.Fatalf("merge: %v", out)
	}

	// recipes use the catalog too
	r := s.call(t, "create_recipe", with(map[string]any{"name": "Омлет " + suffix, "ingredients": []any{
		map[string]any{"name": "яйцо", "description": "3 шт"},
	}}))
	if r["saved"] != false || !strings.Contains(fmt.Sprint(r["needs_choice"]), "Яйца") {
		t.Fatalf("recipe needs_choice: %v", r)
	}
	r = s.call(t, "create_recipe", with(map[string]any{"name": "Омлет " + suffix, "ingredients": []any{
		map[string]any{"name": "Яйца", "description": "3 шт"},
		map[string]any{"name": "Молоко", "description": "50 мл"},
	}}))
	rec := r["recipe"].(map[string]any)
	if r["saved"] != true || !strings.Contains(fmt.Sprint(rec["ingredients"]), "eggs") {
		t.Fatalf("recipe: %v", r)
	}
	s.call(t, "delete_recipe", map[string]any{"recipe_id": rec["id"]})

	// upstream's default "Куриный бульон" (chicken_broth) has no icon and no category
	if it := findItem("Куриный бульон"); it == nil || it.Icon != "" || it.Category != nil {
		t.Fatalf("expected the upstream default without icon/category: %+v", it)
	}
	r = s.call(t, "create_recipe", with(map[string]any{"name": "Суп " + suffix, "ingredients": []any{
		map[string]any{"name": "Куриный бульон", "description": "1 л"},
	}}))
	if r["saved"] != true || !strings.Contains(fmt.Sprint(r["items_missing_icon_or_category"]), "Куриный бульон") {
		t.Fatalf("incomplete item must be reported: %v", r)
	}
	s.call(t, "delete_recipe", map[string]any{"recipe_id": r["recipe"].(map[string]any)["id"]})
	r = s.call(t, "create_recipe", with(map[string]any{"name": "Суп " + suffix, "ingredients": []any{
		map[string]any{"name": "Куриный бульон", "description": "1 л", "icon": "can_soup", "category": "Консервы"},
	}}))
	if r["saved"] != true || r["items_missing_icon_or_category"] != nil || r["updated_catalog_items"] == nil {
		t.Fatalf("fill in: %v", r)
	}
	if it := findItem("Куриный бульон"); it == nil || it.Icon != "can_soup" || it.Category == nil || !strings.Contains(it.Category.Name, "Консервы") {
		t.Fatalf("icon/category not stored: %+v", it)
	}
	s.call(t, "delete_recipe", map[string]any{"recipe_id": r["recipe"].(map[string]any)["id"]})
}
