package kitchenowl

import (
	"encoding/json"
	"time"
)

// Millis is an epoch-milliseconds timestamp as used by the KitchenOwl API.
type Millis int64

// Time converts the timestamp to a time.Time in UTC.
func (m Millis) Time() time.Time { return time.UnixMilli(int64(m)).UTC() }

// MillisOf converts t to epoch milliseconds.
func MillisOf(t time.Time) Millis { return Millis(t.UnixMilli()) }

// User is a KitchenOwl user (as returned by /api/user and inside auth responses).
type User struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Admin    bool   `json:"admin"`
}

// Member is a household member.
type Member struct {
	ID             int     `json:"id"`
	Name           string  `json:"name"`
	Username       string  `json:"username"`
	Owner          bool    `json:"owner"`
	Admin          bool    `json:"admin"`
	ExpenseBalance float64 `json:"expense_balance"`
}

// ShoppingListRef is a shopping list without its items.
type ShoppingListRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Household is a KitchenOwl household.
type Household struct {
	ID                  int              `json:"id"`
	Name                string           `json:"name"`
	Language            string           `json:"language"`
	Currency            string           `json:"currency"`
	Description         string           `json:"description"`
	PlannerFeature      bool             `json:"planner_feature"`
	ExpensesFeature     bool             `json:"expenses_feature"`
	Members             []Member         `json:"member"`
	DefaultShoppingList *ShoppingListRef `json:"default_shopping_list"`
}

// Tag is a recipe tag.
type Tag struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Category is an item category.
type Category struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Item is a household item (ingredient / shopping-list entry) optionally
// annotated with a description and optional flag depending on context.
type Item struct {
	ID          int       `json:"id"`
	Name        string    `json:"name"`
	Icon        string    `json:"icon"`
	Default     bool      `json:"default"`
	Description string    `json:"description"`
	Optional    bool      `json:"optional"`
	CategoryID  *int      `json:"category_id"`
	Category    *Category `json:"category"`
	CreatedAt   Millis    `json:"created_at"`
}

// ItemUpdate is the body of the update-item request. Nil fields are left unchanged.
type ItemUpdate struct {
	Name        *string `json:"name,omitempty"`
	Icon        *string `json:"icon,omitempty"`
	CategoryID  *int    `json:"-"`
	MergeItemID *int    `json:"merge_item_id,omitempty"`
}

// Recipe is a KitchenOwl recipe (full representation).
type Recipe struct {
	ID                  int      `json:"id"`
	Name                string   `json:"name"`
	Description         string   `json:"description"`
	Photo               string   `json:"photo"`
	Time                int      `json:"time"`
	CookTime            int      `json:"cook_time"`
	PrepTime            int      `json:"prep_time"`
	Yields              int      `json:"yields"`
	Source              string   `json:"source"`
	Visibility          int      `json:"visibility"`
	HouseholdID         int      `json:"household_id"`
	Planned             bool     `json:"planned"`
	PlannedCookingDates []Millis `json:"planned_cooking_dates"`
	Items               []Item   `json:"items"`
	Tags                []Tag    `json:"tags"`
	CreatedAt           Millis   `json:"created_at"`
	UpdatedAt           Millis   `json:"updated_at"`
}

// RecipeItemInput is an ingredient in a create/update recipe request.
// Description and Optional are always sent because the upstream update
// handler crashes (500) if a new ingredient lacks them.
type RecipeItemInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Optional    bool   `json:"optional"`
}

// RecipeInput is the body of create/update recipe requests. Nil fields are omitted.
// For updates, a non-nil Items/Tags slice REPLACES the existing ingredients/tags.
type RecipeInput struct {
	Name        *string            `json:"name,omitempty"`
	Description *string            `json:"description,omitempty"`
	Time        *int               `json:"time,omitempty"`
	CookTime    *int               `json:"cook_time,omitempty"`
	PrepTime    *int               `json:"prep_time,omitempty"`
	Yields      *int               `json:"yields,omitempty"`
	Source      *string            `json:"source,omitempty"`
	Photo       *string            `json:"photo,omitempty"`
	Visibility  *int               `json:"visibility,omitempty"`
	Items       *[]RecipeItemInput `json:"items,omitempty"`
	Tags        *[]string          `json:"tags,omitempty"`
}

// ScrapeResult is the response of the recipe scrape endpoint. Nothing is saved.
type ScrapeResult struct {
	Recipe ScrapedRecipe `json:"recipe"`
	// Items maps the original ingredient line to the matched item (with
	// description/optional), or nil if it could not be matched.
	Items map[string]*Item `json:"items"`
}

// ScrapedRecipe is the recipe part of a scrape result.
type ScrapedRecipe struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Photo       string `json:"photo"`
	Time        int    `json:"time"`
	CookTime    int    `json:"cook_time"`
	PrepTime    int    `json:"prep_time"`
	Yields      int    `json:"yields"`
	Source      string `json:"source"`
	// Items and Tags are only filled by the LLM-based fallback scraper.
	Items []Item          `json:"items"`
	Tags  json.RawMessage `json:"tags"`
}

// TagNames returns the scraped tag names; tags may be strings or {name} objects.
func (s ScrapedRecipe) TagNames() []string {
	if len(s.Tags) == 0 {
		return nil
	}
	var strs []string
	if json.Unmarshal(s.Tags, &strs) == nil {
		return strs
	}
	var names []string
	var objs []Tag
	if json.Unmarshal(s.Tags, &objs) == nil {
		for _, t := range objs {
			names = append(names, t.Name)
		}
	}
	return names
}

// ShoppingList is a shopping list with its current and recently removed items.
type ShoppingList struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	HouseholdID int    `json:"household_id"`
	Items       []Item `json:"items"`
	RecentItems []Item `json:"recentItems"`
}

// PlannerEntry is one planned meal.
type PlannerEntry struct {
	RecipeID    int    `json:"recipe_id"`
	CookingDate Millis `json:"cooking_date"`
	Yields      int    `json:"yields"`
	Recipe      Recipe `json:"recipe"`
}

// ExpensePaidFor is one share of an expense.
type ExpensePaidFor struct {
	UserID int `json:"user_id"`
	Factor int `json:"factor"`
}

// ExpenseCategory is an expense category.
type ExpenseCategory struct {
	ID     int      `json:"id"`
	Name   string   `json:"name"`
	Color  *int     `json:"color"`
	Budget *float64 `json:"budget"`
}

// Expense is a household expense.
type Expense struct {
	ID                    int              `json:"id"`
	Name                  string           `json:"name"`
	Amount                float64          `json:"amount"`
	Description           string           `json:"description"`
	Date                  Millis           `json:"date"`
	CategoryID            *int             `json:"category_id"`
	Category              *ExpenseCategory `json:"category"`
	PaidByID              int              `json:"paid_by_id"`
	PaidFor               []ExpensePaidFor `json:"paid_for"`
	ExcludeFromStatistics bool             `json:"exclude_from_statistics"`
}

// ExpenseUser references a user in an expense request.
type ExpenseUser struct {
	ID     int `json:"id"`
	Factor int `json:"factor,omitempty"`
}

// ExpenseInput is the body of the add-expense request. The upstream schema
// rejects unknown fields, so only known ones are sent.
type ExpenseInput struct {
	Name        string        `json:"name"`
	Amount      float64       `json:"amount"`
	Description string        `json:"description,omitempty"`
	Date        *Millis       `json:"date,omitempty"`
	Category    *int          `json:"category,omitempty"`
	PaidBy      ExpenseUser   `json:"paid_by"`
	PaidFor     []ExpenseUser `json:"paid_for"`
}

// ExpenseOverviewStep is one time frame of the expense overview.
type ExpenseOverviewStep struct {
	ByCategory map[string]float64 `json:"by_category"`
	BySubframe map[string]float64 `json:"by_subframe"`
}

// ExpenseFilter holds optional filters for listing expenses.
type ExpenseFilter struct {
	Search         string
	StartAfterID   int
	StartAfterDate *Millis
	EndBeforeDate  *Millis
	CategoryIDs    []int
	OnlyMine       bool
}

// LoginResponse is returned by the login endpoint.
type LoginResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	User         *User  `json:"user"`
}

// Health is the response of the health endpoint.
type Health struct {
	Msg     string `json:"msg"`
	Version int    `json:"version"`
}
