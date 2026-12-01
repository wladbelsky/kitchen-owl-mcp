// Package kofake is an in-memory fake of the subset of the KitchenOwl REST API
// used by kitchenowl-mcp. It mimics upstream quirks that matter to the client
// (plain-text errors, epoch-ms dates, 500 on recipe without description,
// 400 on unknown fields for strict schemas) and is intended for tests only.
package kofake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Server is a fake KitchenOwl instance.
type Server struct {
	*httptest.Server

	mu         sync.Mutex
	nextID     int
	users      map[int]*user
	tokens     map[string]int // token -> user id
	households map[int]*household
	recipes    map[int]*recipe
	tags       map[int]map[string]int // household -> name -> id
	items      map[int]map[string]int // household -> name -> id
	itemNames  map[int]string
	itemIcons  map[int]string
	itemCat    map[int]int        // item -> item category id
	itemHH     map[int]int        // item -> household
	itemCats   map[int][]category // household -> item categories
	lists      map[int]*list
	planner    []*plan
	expenses   map[int]*expense
	categories map[int][]category // household -> categories
	// Scrapes maps a URL to the canned scrape response.
	Scrapes map[string]any
	// Requests records "METHOD /path" of every request, for assertions.
	Requests []string
	// LogoutStatus, when non-zero, makes DELETE /api/auth fail with that status
	// (simulates KitchenOwl being unavailable while a token is revoked).
	LogoutStatus int
}

type user struct {
	ID       int
	Name     string
	Username string
	Password string
}

type household struct {
	ID      int
	Name    string
	Members []int
}

type recipeItem struct {
	ItemID      int
	Description string
	Optional    bool
}

type recipe struct {
	ID          int
	HouseholdID int
	Name        string
	Description string
	Time        int
	CookTime    int
	PrepTime    int
	Yields      int
	Source      string
	Photo       string
	Visibility  int
	Items       []recipeItem
	Tags        []string
}

type listItem struct {
	ItemID      int
	Description string
}

type list struct {
	ID          int
	HouseholdID int
	Name        string
	Items       []listItem
	Recent      []listItem
}

type plan struct {
	HouseholdID int
	RecipeID    int
	Date        int64
	Yields      int
}

type expense struct {
	ID          int
	HouseholdID int
	Name        string
	Amount      float64
	Description string
	Date        int64
	Category    *int
	PaidBy      int
	PaidFor     map[int]int
}

type category struct {
	ID   int
	Name string
}

// DateMin mirrors Python's date.min serialized as epoch ms (unscheduled planner entries).
const DateMin int64 = -62135596800000

// New starts a fake server. Call Close when done.
func New() *Server {
	s := &Server{
		nextID:     100,
		users:      map[int]*user{},
		tokens:     map[string]int{},
		households: map[int]*household{},
		recipes:    map[int]*recipe{},
		tags:       map[int]map[string]int{},
		items:      map[int]map[string]int{},
		itemNames:  map[int]string{},
		itemIcons:  map[int]string{},
		itemCat:    map[int]int{},
		itemHH:     map[int]int{},
		itemCats:   map[int][]category{},
		lists:      map[int]*list{},
		expenses:   map[int]*expense{},
		categories: map[int][]category{},
		Scrapes:    map[string]any{},
	}
	s.Server = httptest.NewServer(s.routes())
	return s
}

func (s *Server) id() int { s.nextID++; return s.nextID }

// AddUser creates a user and returns its id.
func (s *Server) AddUser(username, password, name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.id()
	s.users[id] = &user{ID: id, Name: name, Username: username, Password: password}
	return id
}

// AddToken registers a valid bearer token for a user.
func (s *Server) AddToken(token string, userID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[token] = userID
}

// HasToken reports whether token is (still) valid.
func (s *Server) HasToken(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.tokens[token]
	return ok
}

// SetLogoutStatus sets LogoutStatus under the server lock.
func (s *Server) SetLogoutStatus(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LogoutStatus = code
}

// TokenCount returns the number of valid tokens of a user.
func (s *Server) TokenCount(userID int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, uid := range s.tokens {
		if uid == userID {
			n++
		}
	}
	return n
}

// AddHousehold creates a household with a default shopping list and returns its id.
func (s *Server) AddHousehold(name string, members ...int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.id()
	s.households[id] = &household{ID: id, Name: name, Members: members}
	s.tags[id] = map[string]int{}
	s.items[id] = map[string]int{}
	lid := s.id()
	s.lists[lid] = &list{ID: lid, HouseholdID: id, Name: "Default"}
	s.seedCatalog(id)
	return id
}

// DefaultCatalog is the small item catalog every fake household starts with,
// mimicking KitchenOwl's per-language defaults (name, icon, category).
var DefaultCatalog = [][3]string{
	{"Milk", "milk_carton", "Dairy"},
	{"Bread", "bread", "Bakery"},
	{"Eggs", "eggs", "Dairy"},
	{"Flour", "flour", "Baking"},
	{"Молоко", "milk_carton", "Молочные продукты"},
	{"Яйца", "eggs", "Молочные продукты"},
	{"Картофель", "potato", "Овощи"},
	{"Картофель фри", "", "Заморозка"},
	{"Говяжий бульон", "mayonnaise", "Консервы"},
	{"Куриный бульон", "", ""}, // like upstream's chicken_broth: no icon, no category
}

func (s *Server) seedCatalog(hid int) {
	for _, d := range DefaultCatalog {
		iid := s.itemID(hid, d[0])
		s.itemIcons[iid] = d[1]
		if d[2] != "" {
			s.itemCat[iid] = s.itemCategory(hid, d[2])
		}
	}
}

func (s *Server) itemCategory(hid int, name string) int {
	for _, c := range s.itemCats[hid] {
		if c.Name == name {
			return c.ID
		}
	}
	id := s.id()
	s.itemCats[hid] = append(s.itemCats[hid], category{ID: id, Name: name})
	return id
}

// ItemByName returns the id and icon of a household item (0 if missing).
func (s *Server) ItemByName(hid int, name string) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.items[hid][strings.ToLower(strings.TrimSpace(name))]
	return id, s.itemIcons[id]
}

// AddExpenseCategory creates an expense category.
func (s *Server) AddExpenseCategory(householdID int, name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.id()
	s.categories[householdID] = append(s.categories[householdID], category{ID: id, Name: name})
	return id
}

// ItemCategory returns the category name of a household item ("" if none).
func (s *Server) ItemCategory(hid int, name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.items[hid][strings.ToLower(strings.TrimSpace(name))]
	cid, ok := s.itemCat[id]
	if !ok {
		return ""
	}
	for _, c := range s.itemCats[hid] {
		if c.ID == cid {
			return c.Name
		}
	}
	return ""
}

// RecipeCount returns the number of recipes.
func (s *Server) RecipeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.recipes)
}

// ---- helpers ----------------------------------------------------------------

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	h := func(pattern string, authed bool, fn func(w http.ResponseWriter, r *http.Request, uid int)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.Requests = append(s.Requests, r.Method+" "+r.URL.Path)
			uid := 0
			if authed {
				tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				var ok bool
				if uid, ok = s.tokens[tok]; !ok {
					text(w, 401, "Request unauthorized")
					return
				}
			}
			fn(w, r, uid)
		})
	}

	h("GET /api/health/8M4F88S8ooi4sMbLBfkkV7ctWwgibW6V", false, func(w http.ResponseWriter, r *http.Request, _ int) {
		js(w, map[string]any{"msg": "OK", "version": 128})
	})
	h("POST /api/auth", false, s.login)
	h("POST /api/auth/llt", true, func(w http.ResponseWriter, r *http.Request, uid int) {
		var b map[string]any
		if !strictBody(w, r, &b, "device") || b["device"] == nil {
			return
		}
		tok := fmt.Sprintf("llt-%d-%d", uid, s.id())
		s.tokens[tok] = uid
		js(w, map[string]string{"longlived_token": tok})
	})
	h("DELETE /api/auth", true, func(w http.ResponseWriter, r *http.Request, _ int) {
		if s.LogoutStatus != 0 {
			text(w, s.LogoutStatus, "Something went wrong")
			return
		}
		delete(s.tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		js(w, map[string]string{"msg": "DONE"})
	})
	h("GET /api/user", true, func(w http.ResponseWriter, r *http.Request, uid int) {
		u := s.users[uid]
		js(w, map[string]any{"id": u.ID, "name": u.Name, "username": u.Username, "admin": false})
	})
	h("GET /api/household", true, func(w http.ResponseWriter, r *http.Request, uid int) {
		out := []any{}
		for _, hh := range s.sortedHouseholds() {
			if contains(hh.Members, uid) {
				out = append(out, s.householdDict(hh))
			}
		}
		js(w, out)
	})
	h("GET /api/household/{hid}", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		js(w, s.householdDict(hh))
	}))

	// Recipes
	h("GET /api/household/{hid}/recipe", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		js(w, s.recipesWhere(func(rc *recipe) bool { return rc.HouseholdID == hh.ID }))
	}))
	h("GET /api/household/{hid}/recipe/search", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		q := strings.ToLower(r.URL.Query().Get("query"))
		res := s.recipesWhere(func(rc *recipe) bool {
			return rc.HouseholdID == hh.ID && strings.Contains(strings.ToLower(rc.Name), q)
		})
		if len(res) > 10 {
			res = res[:10]
		}
		js(w, res)
	}))
	h("POST /api/household/{hid}/recipe/filter", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b struct {
			Filter []string `json:"filter"`
		}
		if !decode(w, r, &b) {
			return
		}
		js(w, s.recipesWhere(func(rc *recipe) bool {
			if rc.HouseholdID != hh.ID {
				return false
			}
			for _, t := range rc.Tags {
				for _, f := range b.Filter {
					if t == f {
						return true
					}
				}
			}
			return false
		}))
	}))
	h("POST /api/household/{hid}/recipe", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b map[string]any
		if !decode(w, r, &b) {
			return
		}
		if _, ok := b["name"].(string); !ok {
			text(w, 400, "Request invalid")
			return
		}
		if _, ok := b["description"]; !ok { // upstream KeyError
			text(w, 500, "Something went wrong")
			return
		}
		rc := &recipe{ID: s.id(), HouseholdID: hh.ID}
		s.applyRecipe(rc, b)
		s.recipes[rc.ID] = rc
		js(w, s.recipeDict(rc))
	}))
	h("GET /api/recipe/{id}", true, s.withRecipe(func(w http.ResponseWriter, r *http.Request, rc *recipe) {
		js(w, s.recipeDict(rc))
	}))
	h("POST /api/recipe/{id}", true, s.withRecipe(func(w http.ResponseWriter, r *http.Request, rc *recipe) {
		var b map[string]any
		if !decode(w, r, &b) {
			return
		}
		if items, ok := b["items"].([]any); ok {
			for _, it := range items {
				m := it.(map[string]any)
				if _, ok := m["description"]; !ok {
					text(w, 500, "Something went wrong")
					return
				}
			}
		}
		s.applyRecipe(rc, b)
		js(w, s.recipeDict(rc))
	}))
	h("DELETE /api/recipe/{id}", true, s.withRecipe(func(w http.ResponseWriter, r *http.Request, rc *recipe) {
		delete(s.recipes, rc.ID)
		js(w, map[string]string{"msg": "DONE"})
	}))
	h("POST /api/household/{hid}/recipe/scrape", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b struct {
			URL string `json:"url"`
		}
		if !decode(w, r, &b) {
			return
		}
		res, ok := s.Scrapes[b.URL]
		if !ok {
			text(w, 400, "Unsupported website")
			return
		}
		js(w, res)
	}))
	h("GET /api/household/{hid}/tag", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		out := []any{}
		for name, id := range s.tags[hh.ID] {
			out = append(out, map[string]any{"id": id, "name": name, "household_id": hh.ID})
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].(map[string]any)["name"].(string) < out[j].(map[string]any)["name"].(string)
		})
		js(w, out)
	}))

	// Item catalog
	h("GET /api/household/{hid}/item", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		js(w, s.householdItems(hh.ID))
	}))
	h("GET /api/household/{hid}/item/search", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("query")))
		out := []any{}
		for name, id := range s.items[hh.ID] {
			if q != "" && strings.HasPrefix(name, q) && len(out) < 11 {
				out = append(out, s.itemDict(id, "", false))
			}
		}
		js(w, out)
	}))
	h("POST /api/household/{hid}/item", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b struct {
			Name     string `json:"name"`
			Icon     string `json:"icon"`
			Category *struct {
				ID int `json:"id"`
			} `json:"category"`
		}
		if !decode(w, r, &b) {
			return
		}
		name := strings.TrimSpace(b.Name)
		if _, exists := s.items[hh.ID][strings.ToLower(name)]; exists || name == "" {
			text(w, 400, "Request invalid")
			return
		}
		iid := s.itemID(hh.ID, name)
		if b.Icon != "" {
			s.itemIcons[iid] = b.Icon
		}
		if b.Category != nil {
			s.itemCat[iid] = b.Category.ID
		}
		js(w, s.itemDict(iid, "", false))
	}))
	h("POST /api/item/{id}", true, func(w http.ResponseWriter, r *http.Request, uid int) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		hid, ok := s.itemHH[id]
		if !ok {
			text(w, 404, "Requested resource not found")
			return
		}
		if !contains(s.households[hid].Members, uid) {
			text(w, 403, "Request forbidden")
			return
		}
		var b struct {
			Name     *string `json:"name"`
			Icon     *string `json:"icon"`
			Category *struct {
				ID int `json:"id"`
			} `json:"category"`
			MergeItemID *int `json:"merge_item_id"`
		}
		if !decode(w, r, &b) {
			return
		}
		if b.Icon != nil {
			s.itemIcons[id] = *b.Icon
		}
		if b.Category != nil {
			s.itemCat[id] = b.Category.ID
		}
		if b.Name != nil {
			n := strings.TrimSpace(*b.Name)
			if _, exists := s.items[hid][strings.ToLower(n)]; !exists {
				delete(s.items[hid], strings.ToLower(s.itemNames[id]))
				s.items[hid][strings.ToLower(n)] = id
				s.itemNames[id] = n
			}
		}
		if b.MergeItemID != nil && *b.MergeItemID != id && s.itemHH[*b.MergeItemID] == hid {
			s.mergeItem(id, *b.MergeItemID)
		}
		js(w, s.itemDict(id, "", false))
	})
	h("GET /api/household/{hid}/category", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		out := []any{}
		for _, c := range s.itemCats[hh.ID] {
			out = append(out, map[string]any{"id": c.ID, "name": c.Name})
		}
		js(w, out)
	}))

	// Shopping lists
	h("GET /api/household/{hid}/shoppinglist", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		out := []any{}
		for _, l := range s.sortedLists() {
			if l.HouseholdID == hh.ID {
				out = append(out, s.listDict(l))
			}
		}
		js(w, out)
	}))
	h("POST /api/household/{hid}/shoppinglist", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b map[string]any
		if !strictBody(w, r, &b, "name", "locations") {
			return
		}
		l := &list{ID: s.id(), HouseholdID: hh.ID, Name: fmt.Sprint(b["name"])}
		s.lists[l.ID] = l
		js(w, s.listDict(l))
	}))
	h("POST /api/shoppinglist/{id}/add-item-by-name", true, s.withList(func(w http.ResponseWriter, r *http.Request, l *list) {
		var b map[string]any
		if !strictBody(w, r, &b, "name", "description") {
			return
		}
		iid := s.itemID(l.HouseholdID, fmt.Sprint(b["name"]))
		if l.find(iid) < 0 {
			desc, _ := b["description"].(string)
			l.Items = append(l.Items, listItem{ItemID: iid, Description: desc})
		}
		js(w, s.itemDict(iid, "", false))
	}))
	h("PUT /api/shoppinglist/{id}/item/{item}", true, s.withList(func(w http.ResponseWriter, r *http.Request, l *list) {
		var b map[string]any
		if !strictBody(w, r, &b, "description") {
			return
		}
		iid, _ := strconv.Atoi(r.PathValue("item"))
		if _, ok := s.itemNames[iid]; !ok {
			text(w, 404, "Requested resource not found")
			return
		}
		desc, _ := b["description"].(string)
		if i := l.find(iid); i >= 0 {
			l.Items[i].Description = desc
		} else {
			l.Items = append(l.Items, listItem{ItemID: iid, Description: desc})
		}
		js(w, s.itemDict(iid, desc, false))
	}))
	h("DELETE /api/shoppinglist/{id}/items", true, s.withList(func(w http.ResponseWriter, r *http.Request, l *list) {
		var b struct {
			Items []struct {
				ItemID int `json:"item_id"`
			} `json:"items"`
		}
		if !decode(w, r, &b) {
			return
		}
		for _, it := range b.Items {
			if i := l.find(it.ItemID); i >= 0 {
				l.Recent = append([]listItem{l.Items[i]}, l.Recent...)
				l.Items = append(l.Items[:i], l.Items[i+1:]...)
			}
		}
		js(w, map[string]string{"msg": "DONE"})
	}))
	h("POST /api/shoppinglist/{id}/recipeitems", true, s.withList(func(w http.ResponseWriter, r *http.Request, l *list) {
		var b struct {
			Items []struct {
				ID          int    `json:"id"`
				Description string `json:"description"`
			} `json:"items"`
		}
		if !decode(w, r, &b) {
			return
		}
		for _, it := range b.Items {
			if i := l.find(it.ID); i >= 0 {
				if it.Description != "" {
					l.Items[i].Description = strings.TrimPrefix(l.Items[i].Description+", "+it.Description, ", ")
				}
			} else {
				l.Items = append(l.Items, listItem{ItemID: it.ID, Description: it.Description})
			}
		}
		js(w, map[string]string{"msg": "DONE"})
	}))
	h("GET /api/shoppinglist/{id}/suggested-items", true, s.withList(func(w http.ResponseWriter, r *http.Request, l *list) {
		out := []any{}
		for _, it := range l.Recent {
			if l.find(it.ItemID) < 0 {
				out = append(out, s.itemDict(it.ItemID, "", false))
			}
		}
		js(w, out)
	}))

	// Planner
	h("GET /api/household/{hid}/planner", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		out := []any{}
		for _, p := range s.planner {
			if p.HouseholdID == hh.ID {
				if rc, ok := s.recipes[p.RecipeID]; ok {
					out = append(out, map[string]any{"recipe_id": p.RecipeID, "cooking_date": p.Date,
						"yields": p.Yields, "household_id": hh.ID, "recipe": s.recipeDict(rc), "day": -1})
				}
			}
		}
		js(w, out)
	}))
	h("POST /api/household/{hid}/planner/recipe", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b struct {
			RecipeID    int    `json:"recipe_id"`
			CookingDate *int64 `json:"cooking_date"`
			Yields      int    `json:"yields"`
		}
		if !decode(w, r, &b) {
			return
		}
		rc, ok := s.recipes[b.RecipeID]
		if !ok {
			text(w, 404, "Requested resource not found")
			return
		}
		d := DateMin
		if b.CookingDate != nil {
			t := time.UnixMilli(*b.CookingDate).UTC()
			d = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).UnixMilli()
		}
		for _, p := range s.planner {
			if p.HouseholdID == hh.ID && p.RecipeID == rc.ID && p.Date == d {
				js(w, s.recipeDict(rc))
				return
			}
		}
		s.planner = append(s.planner, &plan{HouseholdID: hh.ID, RecipeID: rc.ID, Date: d, Yields: b.Yields})
		js(w, s.recipeDict(rc))
	}))
	h("DELETE /api/household/{hid}/planner/recipe/{rid}", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b struct {
			CookingDate *int64 `json:"cooking_date"`
		}
		if !decode(w, r, &b) {
			return
		}
		rid, _ := strconv.Atoi(r.PathValue("rid"))
		d := DateMin
		if b.CookingDate != nil {
			t := time.UnixMilli(*b.CookingDate).UTC()
			d = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).UnixMilli()
		}
		for i, p := range s.planner {
			if p.HouseholdID == hh.ID && p.RecipeID == rid && p.Date == d {
				s.planner = append(s.planner[:i], s.planner[i+1:]...)
				break
			}
		}
		js(w, map[string]any{"id": rid})
	}))
	h("GET /api/household/{hid}/planner/suggested-recipes", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		js(w, s.recipesWhere(func(rc *recipe) bool { return rc.HouseholdID == hh.ID }))
	}))

	// Expenses
	h("GET /api/household/{hid}/expense", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		search := strings.ToLower(strings.ReplaceAll(r.URL.Query().Get("search"), "*", ""))
		var es []*expense
		for _, e := range s.expenses {
			if e.HouseholdID == hh.ID && strings.Contains(strings.ToLower(e.Name), search) {
				es = append(es, e)
			}
		}
		sort.Slice(es, func(i, j int) bool { return es[i].Date > es[j].Date })
		out := []any{}
		for _, e := range es {
			out = append(out, s.expenseDict(e))
		}
		js(w, out)
	}))
	h("POST /api/household/{hid}/expense", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		var b map[string]any
		if !strictBody(w, r, &b, "name", "amount", "description", "date", "photo", "category", "paid_by", "paid_for", "exclude_from_statistics") {
			return
		}
		pb, _ := b["paid_by"].(map[string]any)
		pf, _ := b["paid_for"].([]any)
		amount, ok := b["amount"].(float64)
		if pb == nil || len(pf) == 0 || !ok || b["name"] == nil {
			text(w, 400, "Request invalid")
			return
		}
		e := &expense{ID: s.id(), HouseholdID: hh.ID, Name: fmt.Sprint(b["name"]), Amount: amount,
			PaidBy: int(pb["id"].(float64)), PaidFor: map[int]int{}, Date: time.Now().UnixMilli()}
		if d, ok := b["date"].(float64); ok {
			e.Date = int64(d)
		}
		if d, ok := b["description"].(string); ok {
			e.Description = d
		}
		if c, ok := b["category"].(float64); ok {
			ci := int(c)
			e.Category = &ci
		}
		for _, p := range pf {
			m := p.(map[string]any)
			f := 1
			if v, ok := m["factor"].(float64); ok {
				f = int(v)
			}
			e.PaidFor[int(m["id"].(float64))] = f
		}
		s.expenses[e.ID] = e
		js(w, s.expenseDict(e))
	}))
	h("DELETE /api/expense/{id}", true, func(w http.ResponseWriter, r *http.Request, uid int) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		e, ok := s.expenses[id]
		if !ok {
			text(w, 404, "Requested resource not found")
			return
		}
		if !contains(s.households[e.HouseholdID].Members, uid) {
			text(w, 403, "Request forbidden")
			return
		}
		delete(s.expenses, id)
		js(w, map[string]string{"msg": "DONE"})
	})
	h("GET /api/household/{hid}/expense/categories", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		out := []any{}
		for _, c := range s.categories[hh.ID] {
			out = append(out, map[string]any{"id": c.ID, "name": c.Name, "color": nil, "budget": nil})
		}
		js(w, out)
	}))
	h("GET /api/household/{hid}/expense/overview", true, s.withHousehold(func(w http.ResponseWriter, r *http.Request, hh *household) {
		total := map[string]float64{}
		for _, e := range s.expenses {
			if e.HouseholdID == hh.ID {
				k := "-1"
				if e.Category != nil {
					k = strconv.Itoa(*e.Category)
				}
				total[k] += e.Amount
			}
		}
		js(w, map[string]any{"0": map[string]any{"by_category": total, "by_subframe": map[string]float64{}}})
	}))
	return mux
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, _ int) {
	var b map[string]any
	if !strictBody(w, r, &b, "username", "password", "device") {
		return
	}
	for _, u := range s.users {
		if u.Username == b["username"] && u.Password == b["password"] {
			tok := fmt.Sprintf("access-%d-%d", u.ID, s.id())
			s.tokens[tok] = u.ID
			js(w, map[string]any{"access_token": tok, "refresh_token": "refresh-" + tok,
				"user": map[string]any{"id": u.ID, "name": u.Name, "username": u.Username}})
			return
		}
	}
	text(w, 401, "Request unauthorized")
}

func (s *Server) withHousehold(fn func(http.ResponseWriter, *http.Request, *household)) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, uid int) {
		id, _ := strconv.Atoi(r.PathValue("hid"))
		hh, ok := s.households[id]
		if !ok || !contains(hh.Members, uid) {
			text(w, 403, "Request forbidden")
			return
		}
		fn(w, r, hh)
	}
}

func (s *Server) withRecipe(fn func(http.ResponseWriter, *http.Request, *recipe)) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, uid int) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		rc, ok := s.recipes[id]
		if !ok {
			text(w, 404, "Requested resource not found")
			return
		}
		if !contains(s.households[rc.HouseholdID].Members, uid) {
			text(w, 403, "Request forbidden")
			return
		}
		fn(w, r, rc)
	}
}

func (s *Server) withList(fn func(http.ResponseWriter, *http.Request, *list)) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, uid int) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		l, ok := s.lists[id]
		if !ok {
			text(w, 404, "Requested resource not found")
			return
		}
		if !contains(s.households[l.HouseholdID].Members, uid) {
			text(w, 403, "Request forbidden")
			return
		}
		fn(w, r, l)
	}
}

func (s *Server) itemID(householdID int, name string) int {
	key := strings.ToLower(strings.TrimSpace(name))
	if id, ok := s.items[householdID][key]; ok {
		return id
	}
	id := s.id()
	s.items[householdID][key] = id
	s.itemNames[id] = strings.TrimSpace(name)
	s.itemHH[id] = householdID
	return id
}

func (s *Server) applyRecipe(rc *recipe, b map[string]any) {
	str := func(k string, dst *string) {
		if v, ok := b[k].(string); ok {
			*dst = v
		}
	}
	num := func(k string, dst *int) {
		if v, ok := b[k].(float64); ok {
			*dst = int(v)
		}
	}
	str("name", &rc.Name)
	str("description", &rc.Description)
	str("source", &rc.Source)
	str("photo", &rc.Photo)
	num("time", &rc.Time)
	num("cook_time", &rc.CookTime)
	num("prep_time", &rc.PrepTime)
	num("yields", &rc.Yields)
	num("visibility", &rc.Visibility)
	if items, ok := b["items"].([]any); ok {
		rc.Items = nil
		for _, it := range items {
			m := it.(map[string]any)
			desc, _ := m["description"].(string)
			opt, ok := m["optional"].(bool)
			if !ok {
				opt = true
			}
			rc.Items = append(rc.Items, recipeItem{ItemID: s.itemID(rc.HouseholdID, fmt.Sprint(m["name"])), Description: desc, Optional: opt})
		}
	}
	if tags, ok := b["tags"].([]any); ok {
		rc.Tags = nil
		for _, t := range tags {
			name := fmt.Sprint(t)
			if _, ok := s.tags[rc.HouseholdID][name]; !ok {
				s.tags[rc.HouseholdID][name] = s.id()
			}
			rc.Tags = append(rc.Tags, name)
		}
	}
}

func (s *Server) recipeDict(rc *recipe) map[string]any {
	items := []any{}
	for _, it := range rc.Items {
		items = append(items, s.itemDict(it.ItemID, it.Description, it.Optional))
	}
	tags := []any{}
	for _, t := range rc.Tags {
		tags = append(tags, map[string]any{"id": s.tags[rc.HouseholdID][t], "name": t})
	}
	var dates []int64
	for _, p := range s.planner {
		if p.RecipeID == rc.ID {
			dates = append(dates, p.Date)
		}
	}
	var photo any
	if rc.Photo != "" {
		photo = rc.Photo
	}
	return map[string]any{"id": rc.ID, "name": rc.Name, "description": rc.Description, "time": rc.Time,
		"cook_time": rc.CookTime, "prep_time": rc.PrepTime, "yields": rc.Yields, "source": rc.Source,
		"photo": photo, "visibility": rc.Visibility, "household_id": rc.HouseholdID, "items": items, "tags": tags,
		"planned": len(dates) > 0, "planned_cooking_dates": dates, "created_at": 0, "updated_at": 0}
}

func (s *Server) recipesWhere(pred func(*recipe) bool) []any {
	var rs []*recipe
	for _, rc := range s.recipes {
		if pred(rc) {
			rs = append(rs, rc)
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].Name < rs[j].Name })
	out := []any{}
	for _, rc := range rs {
		out = append(out, s.recipeDict(rc))
	}
	return out
}

func (s *Server) itemDict(id int, desc string, optional bool) map[string]any {
	d := map[string]any{"id": id, "name": s.itemNames[id], "description": desc, "optional": optional, "category_id": nil}
	if icon := s.itemIcons[id]; icon != "" {
		d["icon"] = icon
	}
	if cid, ok := s.itemCat[id]; ok {
		d["category_id"] = cid
		for _, c := range s.itemCats[s.itemHH[id]] {
			if c.ID == cid {
				d["category"] = map[string]any{"id": c.ID, "name": c.Name}
			}
		}
	}
	return d
}

func (s *Server) householdItems(hid int) []any {
	var ids []int
	for _, id := range s.items[hid] {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return s.itemNames[ids[i]] < s.itemNames[ids[j]] })
	out := []any{}
	for _, id := range ids {
		out = append(out, s.itemDict(id, "", false))
	}
	return out
}

// mergeItem moves list and recipe references from dup to keep and deletes dup.
func (s *Server) mergeItem(keep, dup int) {
	for _, l := range s.lists {
		if i := l.find(dup); i >= 0 {
			if l.find(keep) >= 0 {
				l.Items = append(l.Items[:i], l.Items[i+1:]...)
			} else {
				l.Items[i].ItemID = keep
			}
		}
	}
	for _, rc := range s.recipes {
		for i := range rc.Items {
			if rc.Items[i].ItemID == dup {
				rc.Items[i].ItemID = keep
			}
		}
	}
	if s.itemIcons[keep] == "" {
		s.itemIcons[keep] = s.itemIcons[dup]
	}
	hid := s.itemHH[dup]
	delete(s.items[hid], strings.ToLower(s.itemNames[dup]))
	delete(s.itemNames, dup)
	delete(s.itemIcons, dup)
	delete(s.itemCat, dup)
	delete(s.itemHH, dup)
}

func (s *Server) listDict(l *list) map[string]any {
	items, recent := []any{}, []any{}
	for _, it := range l.Items {
		items = append(items, s.itemDict(it.ItemID, it.Description, false))
	}
	for _, it := range l.Recent {
		recent = append(recent, s.itemDict(it.ItemID, it.Description, false))
	}
	return map[string]any{"id": l.ID, "name": l.Name, "household_id": l.HouseholdID, "items": items, "recentItems": recent}
}

func (s *Server) householdDict(hh *household) map[string]any {
	members := []any{}
	for _, uid := range hh.Members {
		u := s.users[uid]
		bal := 0.0
		for _, e := range s.expenses {
			if e.HouseholdID != hh.ID {
				continue
			}
			if e.PaidBy == uid {
				bal += e.Amount
			}
			total := 0
			for _, f := range e.PaidFor {
				total += f
			}
			if f, ok := e.PaidFor[uid]; ok && total > 0 {
				bal -= e.Amount * float64(f) / float64(total)
			}
		}
		members = append(members, map[string]any{"id": u.ID, "name": u.Name, "username": u.Username, "expense_balance": bal})
	}
	var def any
	for _, l := range s.sortedLists() {
		if l.HouseholdID == hh.ID {
			def = map[string]any{"id": l.ID, "name": l.Name}
			break
		}
	}
	return map[string]any{"id": hh.ID, "name": hh.Name, "member": members, "default_shopping_list": def,
		"planner_feature": true, "expenses_feature": true, "currency": "EUR", "language": "en"}
}

func (s *Server) expenseDict(e *expense) map[string]any {
	pf := []any{}
	for uid, f := range e.PaidFor {
		pf = append(pf, map[string]any{"user_id": uid, "factor": f})
	}
	var cat any
	if e.Category != nil {
		for _, c := range s.categories[e.HouseholdID] {
			if c.ID == *e.Category {
				cat = map[string]any{"id": c.ID, "name": c.Name}
			}
		}
	}
	return map[string]any{"id": e.ID, "name": e.Name, "amount": e.Amount, "description": e.Description, "date": e.Date,
		"category_id": e.Category, "category": cat, "paid_by_id": e.PaidBy, "paid_for": pf, "household_id": e.HouseholdID}
}

func (s *Server) sortedHouseholds() []*household {
	var out []*household
	for _, hh := range s.households {
		out = append(out, hh)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Server) sortedLists() []*list {
	var out []*list
	for _, l := range s.lists {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (l *list) find(itemID int) int {
	for i, it := range l.Items {
		if it.ItemID == itemID {
			return i
		}
	}
	return -1
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		text(w, 400, "Request invalid")
		return false
	}
	return true
}

// strictBody decodes a JSON object and rejects unknown keys like marshmallow schemas without EXCLUDE.
func strictBody(w http.ResponseWriter, r *http.Request, dst *map[string]any, allowed ...string) bool {
	if !decode(w, r, dst) {
		return false
	}
	for k := range *dst {
		ok := false
		for _, a := range allowed {
			if k == a {
				ok = true
			}
		}
		if !ok {
			text(w, 400, "Request invalid")
			return false
		}
	}
	return true
}

func js(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func text(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(msg))
}
