package tools

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

type householdOut struct {
	ID                  int      `json:"id"`
	Name                string   `json:"name"`
	Currency            string   `json:"currency,omitempty"`
	Language            string   `json:"language,omitempty"`
	Members             []string `json:"members"`
	DefaultShoppingList int      `json:"default_shopping_list_id,omitempty"`
	PlannerEnabled      bool     `json:"planner_enabled"`
	ExpensesEnabled     bool     `json:"expenses_enabled"`
	IsDefault           bool     `json:"is_default,omitempty"`
}

type noArgs struct{}

func (t *toolset) registerHouseholds(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_households",
		Description: "List the KitchenOwl households the user belongs to (id, name, members, default shopping list). Most other tools take an optional household_id.",
		Annotations: readOnly("List households"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, _ noArgs) (any, error) {
		hs, err := c.Households(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]householdOut, 0, len(hs))
		for _, h := range hs {
			o := householdOut{ID: h.ID, Name: h.Name, Currency: h.Currency, Language: h.Language,
				PlannerEnabled: h.PlannerFeature, ExpensesEnabled: h.ExpensesFeature,
				IsDefault: t.DefaultHousehold == h.ID || (t.DefaultHousehold == 0 && len(hs) == 1)}
			for _, m := range h.Members {
				o.Members = append(o.Members, memberLabel(m))
			}
			if h.DefaultShoppingList != nil {
				o.DefaultShoppingList = h.DefaultShoppingList.ID
			}
			out = append(out, o)
		}
		return map[string]any{"households": out}, nil
	}))
}

func memberLabel(m kitchenowl.Member) string {
	if m.Name != "" && m.Name != m.Username {
		return m.Name + " (@" + m.Username + ")"
	}
	return "@" + m.Username
}
