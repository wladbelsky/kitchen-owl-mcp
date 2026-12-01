package tools

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

type mealOut struct {
	Date       string `json:"date"` // YYYY-MM-DD or "unscheduled"
	Weekday    string `json:"weekday,omitempty"`
	RecipeID   int    `json:"recipe_id"`
	RecipeName string `json:"recipe_name"`
	Yields     int    `json:"yields,omitempty"`
}

type mealPlanIn struct {
	HouseholdArg
	From               string `json:"from,omitempty" jsonschema:"first date to include, YYYY-MM-DD"`
	To                 string `json:"to,omitempty" jsonschema:"last date to include, YYYY-MM-DD"`
	ExcludeUnscheduled bool   `json:"exclude_unscheduled,omitempty" jsonschema:"hide recipes planned without a date"`
}

type planRecipeIn struct {
	HouseholdArg
	RecipeID int    `json:"recipe_id" jsonschema:"recipe to plan"`
	Date     string `json:"date,omitempty" jsonschema:"cooking date YYYY-MM-DD; omit to add it to the plan without a date"`
	Yields   int    `json:"yields,omitempty" jsonschema:"servings to cook (defaults to the recipe's yields)"`
}

type unplanRecipeIn struct {
	HouseholdArg
	RecipeID int    `json:"recipe_id" jsonschema:"recipe to remove from the plan"`
	Date     string `json:"date,omitempty" jsonschema:"date of the entry to remove, YYYY-MM-DD; omit for the unscheduled entry"`
}

func (t *toolset) registerPlanner(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_meal_plan",
		Description: "Show the meal planner: which recipes are planned on which dates (plus unscheduled ones). Filter with from/to (YYYY-MM-DD).",
		Annotations: readOnly("Get meal plan"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in mealPlanIn) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		var from, to string
		if in.From != "" {
			if _, err := plannerDate(in.From); err != nil {
				return nil, err
			}
			from = strings.TrimSpace(in.From)
		}
		if in.To != "" {
			if _, err := plannerDate(in.To); err != nil {
				return nil, err
			}
			to = strings.TrimSpace(in.To)
		}
		entries, err := c.Planner(ctx, hid)
		if err != nil {
			return nil, err
		}
		meals := []mealOut{}
		for _, e := range entries {
			d := formatPlannerDate(e.CookingDate)
			m := mealOut{Date: d, RecipeID: e.RecipeID, RecipeName: e.Recipe.Name, Yields: e.Yields}
			if d == "" {
				if in.ExcludeUnscheduled {
					continue
				}
				m.Date = "unscheduled"
			} else {
				if (from != "" && d < from) || (to != "" && d > to) {
					continue
				}
				m.Weekday = e.CookingDate.Time().Weekday().String()
			}
			meals = append(meals, m)
		}
		sort.SliceStable(meals, func(i, j int) bool { return meals[i].Date < meals[j].Date })
		return map[string]any{"household_id": hid, "today": t.Now().In(t.Location).Format(dateLayout), "meals": meals}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "plan_recipe",
		Description: "Put a recipe on the meal planner for a date (YYYY-MM-DD) or without a date.",
		Annotations: write("Plan recipe", true),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in planRecipeIn) (any, error) {
		if in.RecipeID <= 0 {
			return nil, errors.New("recipe_id is required")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		var date *kitchenowl.Millis
		if in.Date != "" {
			d, err := plannerDate(in.Date)
			if err != nil {
				return nil, err
			}
			date = &d
		}
		if err := c.PlanRecipe(ctx, hid, in.RecipeID, date, in.Yields); err != nil {
			return nil, err
		}
		when := "unscheduled"
		if date != nil {
			when = in.Date
		}
		return map[string]any{"household_id": hid, "recipe_id": in.RecipeID, "date": when, "planned": true}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "unplan_recipe",
		Description: "Remove a recipe from the meal planner on a given date (or its unscheduled entry).",
		Annotations: write("Unplan recipe", true),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in unplanRecipeIn) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		var date *kitchenowl.Millis
		if in.Date != "" {
			d, err := plannerDate(in.Date)
			if err != nil {
				return nil, err
			}
			date = &d
		}
		if err := c.UnplanRecipe(ctx, hid, in.RecipeID, date); err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "recipe_id": in.RecipeID, "removed": true}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_recipe_suggestions",
		Description: "Recipes KitchenOwl suggests cooking next (based on history), useful for planning the week.",
		Annotations: readOnly("Recipe suggestions"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in HouseholdArg) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		rs, err := c.SuggestedRecipes(ctx, hid)
		if err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "recipes": summarize(rs)}, nil
	}))
}
