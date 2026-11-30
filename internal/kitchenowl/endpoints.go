package kitchenowl

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// ---- Auth & users ----------------------------------------------------------

// Health calls the unauthenticated health endpoint.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	var h Health
	return &h, c.do(ctx, http.MethodGet, HealthPath, nil, nil, &h)
}

// Login exchanges username (or e-mail) and password for a short-lived session.
func (c *Client) Login(ctx context.Context, username, password, device string) (*LoginResponse, error) {
	body := map[string]string{"username": username, "password": password}
	if device != "" {
		body["device"] = device
	}
	var r LoginResponse
	return &r, c.do(ctx, http.MethodPost, "/api/auth", nil, body, &r)
}

// CreateLongLivedToken creates a non-expiring token named device for the current user.
func (c *Client) CreateLongLivedToken(ctx context.Context, device string) (string, error) {
	var r struct {
		Token string `json:"longlived_token"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/auth/llt", nil, map[string]string{"device": device}, &r); err != nil {
		return "", err
	}
	if r.Token == "" {
		return "", fmt.Errorf("kitchenowl: empty long-lived token in response")
	}
	return r.Token, nil
}

// Logout revokes the token (family) used by this client.
func (c *Client) Logout(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/api/auth", nil, nil, nil)
}

// CurrentUser returns the user the token belongs to.
func (c *Client) CurrentUser(ctx context.Context) (*User, error) {
	var u User
	return &u, c.do(ctx, http.MethodGet, "/api/user", nil, nil, &u)
}

// ---- Households ------------------------------------------------------------

// Households lists the households of the current user.
func (c *Client) Households(ctx context.Context) ([]Household, error) {
	var hs []Household
	return hs, c.do(ctx, http.MethodGet, "/api/household", nil, nil, &hs)
}

// Household returns one household.
func (c *Client) Household(ctx context.Context, id int) (*Household, error) {
	var h Household
	return &h, c.do(ctx, http.MethodGet, fmt.Sprintf("/api/household/%d", id), nil, nil, &h)
}

// ---- Recipes ---------------------------------------------------------------

// Recipes lists all recipes of a household.
func (c *Client) Recipes(ctx context.Context, householdID int) ([]Recipe, error) {
	var rs []Recipe
	return rs, c.do(ctx, http.MethodGet, householdPath(householdID, "/recipe"), nil, nil, &rs)
}

// RecipesByTags lists recipes that have the given tags.
func (c *Client) RecipesByTags(ctx context.Context, householdID int, tags []string) ([]Recipe, error) {
	var rs []Recipe
	return rs, c.do(ctx, http.MethodPost, householdPath(householdID, "/recipe/filter"), nil,
		map[string][]string{"filter": tags}, &rs)
}

// SearchRecipes fuzzy-searches recipes by name (upstream returns at most 10).
func (c *Client) SearchRecipes(ctx context.Context, householdID int, query string) ([]Recipe, error) {
	var rs []Recipe
	return rs, c.do(ctx, http.MethodGet, householdPath(householdID, "/recipe/search"),
		url.Values{"query": {query}}, nil, &rs)
}

// Recipe returns one recipe.
func (c *Client) Recipe(ctx context.Context, id int) (*Recipe, error) {
	var r Recipe
	return &r, c.do(ctx, http.MethodGet, fmt.Sprintf("/api/recipe/%d", id), nil, nil, &r)
}

// CreateRecipe creates a recipe. Name is required.
func (c *Client) CreateRecipe(ctx context.Context, householdID int, in RecipeInput) (*Recipe, error) {
	if in.Name == nil || *in.Name == "" {
		return nil, fmt.Errorf("kitchenowl: recipe name is required")
	}
	if in.Description == nil { // upstream answers 500 without it
		empty := ""
		in.Description = &empty
	}
	var r Recipe
	return &r, c.do(ctx, http.MethodPost, householdPath(householdID, "/recipe"), nil, in, &r)
}

// UpdateRecipe partially updates a recipe. Non-nil Items/Tags replace the existing ones.
func (c *Client) UpdateRecipe(ctx context.Context, id int, in RecipeInput) (*Recipe, error) {
	var r Recipe
	return &r, c.do(ctx, http.MethodPost, fmt.Sprintf("/api/recipe/%d", id), nil, in, &r)
}

// DeleteRecipe deletes a recipe.
func (c *Client) DeleteRecipe(ctx context.Context, id int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/api/recipe/%d", id), nil, nil, nil)
}

// ScrapeRecipe asks KitchenOwl to parse a recipe web page. Nothing is saved.
func (c *Client) ScrapeRecipe(ctx context.Context, householdID int, pageURL string) (*ScrapeResult, error) {
	var r ScrapeResult
	return &r, c.do(ctx, http.MethodPost, householdPath(householdID, "/recipe/scrape"), nil,
		map[string]string{"url": pageURL}, &r)
}

// Tags lists the recipe tags of a household.
func (c *Client) Tags(ctx context.Context, householdID int) ([]Tag, error) {
	var ts []Tag
	return ts, c.do(ctx, http.MethodGet, householdPath(householdID, "/tag"), nil, nil, &ts)
}

// ---- Items (the household's product catalog) -------------------------------

// Items lists all items of a household (the catalog: defaults imported for the
// household language plus user-created items).
func (c *Client) Items(ctx context.Context, householdID int) ([]Item, error) {
	var its []Item
	return its, c.do(ctx, http.MethodGet, householdPath(householdID, "/item"), nil, nil, &its)
}

// SearchItems runs upstream's fuzzy item search (at most ~11 results).
func (c *Client) SearchItems(ctx context.Context, householdID int, query string) ([]Item, error) {
	var its []Item
	return its, c.do(ctx, http.MethodGet, householdPath(householdID, "/item/search"), url.Values{"query": {query}}, nil, &its)
}

// CreateItem adds an item to the household catalog. Upstream answers 400 if the name exists.
func (c *Client) CreateItem(ctx context.Context, householdID int, name, icon string, categoryID *int) (*Item, error) {
	body := map[string]any{"name": name}
	if icon != "" {
		body["icon"] = icon
	}
	if categoryID != nil {
		body["category"] = map[string]int{"id": *categoryID}
	}
	var it Item
	return &it, c.do(ctx, http.MethodPost, householdPath(householdID, "/item"), nil, body, &it)
}

// UpdateItem changes an item. MergeItemID merges that item INTO this one: its
// recipe and shopping-list entries move here and it is deleted upstream.
func (c *Client) UpdateItem(ctx context.Context, id int, u ItemUpdate) (*Item, error) {
	body := map[string]any{}
	if u.Name != nil {
		body["name"] = *u.Name
	}
	if u.Icon != nil {
		body["icon"] = *u.Icon
	}
	if u.CategoryID != nil {
		body["category"] = map[string]int{"id": *u.CategoryID}
	}
	if u.MergeItemID != nil {
		body["merge_item_id"] = *u.MergeItemID
	}
	var it Item
	return &it, c.do(ctx, http.MethodPost, fmt.Sprintf("/api/item/%d", id), nil, body, &it)
}

// Categories lists the household's item categories (shop sections).
func (c *Client) Categories(ctx context.Context, householdID int) ([]Category, error) {
	var cs []Category
	return cs, c.do(ctx, http.MethodGet, householdPath(householdID, "/category"), nil, nil, &cs)
}

// ---- Shopping lists --------------------------------------------------------

// ShoppingLists lists all shopping lists of a household including their items
// and up to recentLimit recently removed items.
func (c *Client) ShoppingLists(ctx context.Context, householdID, recentLimit int) ([]ShoppingList, error) {
	q := url.Values{}
	if recentLimit > 0 {
		q.Set("recent_limit", strconv.Itoa(recentLimit))
	}
	var ls []ShoppingList
	return ls, c.do(ctx, http.MethodGet, householdPath(householdID, "/shoppinglist"), q, nil, &ls)
}

// CreateShoppingList creates a shopping list.
func (c *Client) CreateShoppingList(ctx context.Context, householdID int, name string) (*ShoppingList, error) {
	var l ShoppingList
	return &l, c.do(ctx, http.MethodPost, householdPath(householdID, "/shoppinglist"), nil,
		map[string]string{"name": name}, &l)
}

// AddItemByName adds an item to a list (creating the item if needed). If the
// item is already on the list nothing changes upstream. Returns the item.
func (c *Client) AddItemByName(ctx context.Context, listID int, name, description string) (*Item, error) {
	body := map[string]string{"name": name}
	if description != "" {
		body["description"] = description
	}
	var it Item
	return &it, c.do(ctx, http.MethodPost, fmt.Sprintf("/api/shoppinglist/%d/add-item-by-name", listID), nil, body, &it)
}

// SetItemDescription adds the item to the list if missing and sets its description.
func (c *Client) SetItemDescription(ctx context.Context, listID, itemID int, description string) error {
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/api/shoppinglist/%d/item/%d", listID, itemID), nil,
		map[string]string{"description": description}, nil)
}

// RemoveItems removes items from a list (i.e. ticks them off).
func (c *Client) RemoveItems(ctx context.Context, listID int, itemIDs []int) error {
	type ref struct {
		ItemID int `json:"item_id"`
	}
	items := make([]ref, 0, len(itemIDs))
	for _, id := range itemIDs {
		items = append(items, ref{ItemID: id})
	}
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/api/shoppinglist/%d/items", listID), nil,
		map[string]any{"items": items}, nil)
}

// RecipeItemRef is an ingredient sent to the add-recipe-items endpoint.
type RecipeItemRef struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Optional    bool   `json:"optional"`
}

// AddRecipeItems adds recipe ingredients to a list, merging descriptions upstream.
func (c *Client) AddRecipeItems(ctx context.Context, listID int, items []RecipeItemRef) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/api/shoppinglist/%d/recipeitems", listID), nil,
		map[string]any{"items": items}, nil)
}

// SuggestedItems returns items KitchenOwl suggests adding to the list.
func (c *Client) SuggestedItems(ctx context.Context, listID int) ([]Item, error) {
	var its []Item
	return its, c.do(ctx, http.MethodGet, fmt.Sprintf("/api/shoppinglist/%d/suggested-items", listID), nil, nil, &its)
}

// ---- Meal planner ----------------------------------------------------------

// Planner lists all planned meals of a household.
func (c *Client) Planner(ctx context.Context, householdID int) ([]PlannerEntry, error) {
	var es []PlannerEntry
	return es, c.do(ctx, http.MethodGet, householdPath(householdID, "/planner"), nil, nil, &es)
}

// PlanRecipe puts a recipe on the planner. A nil date means "unscheduled".
func (c *Client) PlanRecipe(ctx context.Context, householdID, recipeID int, date *Millis, yields int) error {
	body := map[string]any{"recipe_id": recipeID}
	if date != nil {
		body["cooking_date"] = *date
	}
	if yields > 0 {
		body["yields"] = yields
	}
	return c.do(ctx, http.MethodPost, householdPath(householdID, "/planner/recipe"), nil, body, nil)
}

// UnplanRecipe removes a recipe from the planner on date (nil = unscheduled entry).
func (c *Client) UnplanRecipe(ctx context.Context, householdID, recipeID int, date *Millis) error {
	body := map[string]any{}
	if date != nil {
		body["cooking_date"] = *date
	}
	return c.do(ctx, http.MethodDelete, householdPath(householdID, fmt.Sprintf("/planner/recipe/%d", recipeID)), nil, body, nil)
}

// SuggestedRecipes returns recipe suggestions for the planner.
func (c *Client) SuggestedRecipes(ctx context.Context, householdID int) ([]Recipe, error) {
	var rs []Recipe
	return rs, c.do(ctx, http.MethodGet, householdPath(householdID, "/planner/suggested-recipes"), nil, nil, &rs)
}

// ---- Expenses --------------------------------------------------------------

// Expenses lists expenses (newest first, upstream page size 30).
func (c *Client) Expenses(ctx context.Context, householdID int, f ExpenseFilter) ([]Expense, error) {
	q := url.Values{}
	if f.Search != "" {
		q.Set("search", f.Search)
	}
	if f.StartAfterID > 0 {
		q.Set("startAfterId", strconv.Itoa(f.StartAfterID))
	}
	if f.StartAfterDate != nil {
		q.Set("startAfterDate", strconv.FormatInt(int64(*f.StartAfterDate), 10))
	}
	if f.EndBeforeDate != nil {
		q.Set("endBeforeDate", strconv.FormatInt(int64(*f.EndBeforeDate), 10))
	}
	for _, id := range f.CategoryIDs {
		q.Add("filter", strconv.Itoa(id))
	}
	if f.OnlyMine {
		q.Set("view", "1")
	}
	var es []Expense
	return es, c.do(ctx, http.MethodGet, householdPath(householdID, "/expense"), q, nil, &es)
}

// AddExpense creates an expense.
func (c *Client) AddExpense(ctx context.Context, householdID int, in ExpenseInput) (*Expense, error) {
	var e Expense
	return &e, c.do(ctx, http.MethodPost, householdPath(householdID, "/expense"), nil, in, &e)
}

// DeleteExpense deletes an expense.
func (c *Client) DeleteExpense(ctx context.Context, id int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/api/expense/%d", id), nil, nil, nil)
}

// ExpenseCategories lists expense categories.
func (c *Client) ExpenseCategories(ctx context.Context, householdID int) ([]ExpenseCategory, error) {
	var cs []ExpenseCategory
	return cs, c.do(ctx, http.MethodGet, householdPath(householdID, "/expense/categories"), nil, nil, &cs)
}

// ExpenseOverview returns spending per category for the last `steps` frames.
// frame: 0 day, 1 week, 2 month, 3 year.
func (c *Client) ExpenseOverview(ctx context.Context, householdID, frame, steps int, onlyMine bool) (map[string]ExpenseOverviewStep, error) {
	q := url.Values{"frame": {strconv.Itoa(frame)}, "steps": {strconv.Itoa(steps)}}
	if onlyMine {
		q.Set("view", "1")
	}
	var r map[string]ExpenseOverviewStep
	return r, c.do(ctx, http.MethodGet, householdPath(householdID, "/expense/overview"), q, nil, &r)
}
