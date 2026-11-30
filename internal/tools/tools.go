// Package tools registers the KitchenOwl MCP tools on an mcp.Server.
package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

// ClientFunc returns the KitchenOwl client to use for a tool call (it carries
// the caller's KitchenOwl token).
type ClientFunc func(ctx context.Context, req *mcp.CallToolRequest) (*kitchenowl.Client, error)

// Options configure the tools.
type Options struct {
	Client           ClientFunc
	DefaultHousehold int
	// Location is used to interpret and display expense dates. Defaults to time.Local.
	Location *time.Location
	// Now is overridable for tests.
	Now func() time.Time
}

type toolset struct{ Options }

// Register adds all tools to s.
func Register(s *mcp.Server, o Options) {
	if o.Location == nil {
		o.Location = time.Local
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	t := &toolset{o}
	t.registerHouseholds(s)
	t.registerRecipes(s)
	t.registerShopping(s)
	t.registerItems(s)
	t.registerPlanner(s)
	t.registerExpenses(s)
}

// ---- tool registration helpers ----------------------------------------------

func boolPtr(b bool) *bool { return &b }

// readOnly / write / destructive build tool annotations.
func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
}

func write(title string, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: boolPtr(false), IdempotentHint: idempotent, OpenWorldHint: boolPtr(false)}
}

func destructive(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: boolPtr(true), IdempotentHint: true, OpenWorldHint: boolPtr(false)}
}

// handler adapts a function that needs a KitchenOwl client to an mcp tool handler
// and turns upstream errors into helpful tool errors.
func handler[In any](t *toolset, fn func(ctx context.Context, c *kitchenowl.Client, in In) (any, error)) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		c, err := t.Client(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		out, err := fn(ctx, c, in)
		if err != nil {
			return nil, nil, friendly(err)
		}
		return nil, out, nil
	}
}

func friendly(err error) error {
	var apiErr *kitchenowl.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("KitchenOwl rejected the credentials (401): the KitchenOwl token was revoked or expired; reconnect the MCP connector. (%w)", err)
	case http.StatusForbidden:
		return fmt.Errorf("access denied (403): the user is not a member of that household or resource. (%w)", err)
	case http.StatusNotFound:
		return fmt.Errorf("not found (404): check the id. (%w)", err)
	}
	return err
}

// ---- household resolution ---------------------------------------------------

// HouseholdArg is embedded in inputs of household-scoped tools.
type HouseholdArg struct {
	HouseholdID int `json:"household_id,omitempty" jsonschema:"KitchenOwl household id. Optional when the user has a single household or a default is configured; use list_households to find it."`
}

func (t *toolset) household(ctx context.Context, c *kitchenowl.Client, id int) (int, error) {
	if id > 0 {
		return id, nil
	}
	if t.DefaultHousehold > 0 {
		return t.DefaultHousehold, nil
	}
	hs, err := c.Households(ctx)
	if err != nil {
		return 0, err
	}
	switch len(hs) {
	case 0:
		return 0, errors.New("the user is not a member of any KitchenOwl household; create one in KitchenOwl first")
	case 1:
		return hs[0].ID, nil
	}
	names := make([]string, 0, len(hs))
	for _, h := range hs {
		names = append(names, fmt.Sprintf("%d (%s)", h.ID, h.Name))
	}
	return 0, fmt.Errorf("the user has several households; pass household_id, one of: %s", strings.Join(names, ", "))
}

// ---- date helpers ------------------------------------------------------------

const dateLayout = "2006-01-02"

// plannerDate converts YYYY-MM-DD to the planner's representation: UTC midnight in epoch ms
// (upstream takes the UTC calendar date of the timestamp).
func plannerDate(s string) (kitchenowl.Millis, error) {
	d, err := time.ParseInLocation(dateLayout, strings.TrimSpace(s), time.UTC)
	if err != nil {
		return 0, fmt.Errorf("invalid date %q, expected YYYY-MM-DD", s)
	}
	return kitchenowl.MillisOf(d), nil
}

// formatPlannerDate returns YYYY-MM-DD, or "" for unscheduled entries (Python date.min).
func formatPlannerDate(m kitchenowl.Millis) string {
	t := m.Time()
	if t.Year() < 1971 {
		return ""
	}
	return t.Format(dateLayout)
}

// parseDateTime accepts YYYY-MM-DD (interpreted in loc) or RFC 3339.
func parseDateTime(s string, loc *time.Location) (time.Time, bool, error) {
	s = strings.TrimSpace(s)
	if d, err := time.ParseInLocation(dateLayout, s, loc); err == nil {
		return d, true, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, false, nil
	}
	return time.Time{}, false, fmt.Errorf("invalid date %q, expected YYYY-MM-DD or RFC 3339", s)
}

func ptr[T any](v T) *T { return &v }

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
