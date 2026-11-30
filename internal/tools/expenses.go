package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

type expenseOut struct {
	ID          int      `json:"id"`
	Name        string   `json:"name"`
	Amount      float64  `json:"amount"`
	Date        string   `json:"date"`
	Category    string   `json:"category,omitempty"`
	PaidBy      string   `json:"paid_by"`
	PaidFor     []string `json:"paid_for"`
	Description string   `json:"description,omitempty"`
}

type listExpensesIn struct {
	HouseholdArg
	Search        string `json:"search,omitempty" jsonschema:"filter by name; * is a wildcard"`
	From          string `json:"from,omitempty" jsonschema:"only expenses on or after this date (YYYY-MM-DD)"`
	To            string `json:"to,omitempty" jsonschema:"only expenses on or before this date (YYYY-MM-DD)"`
	Category      string `json:"category,omitempty" jsonschema:"expense category name or id"`
	OnlyMine      bool   `json:"only_mine,omitempty" jsonschema:"only expenses the current user shares in"`
	BeforeID      int    `json:"before_id,omitempty" jsonschema:"pagination: return expenses older than this expense id (results come 30 at a time, newest first)"`
	IncludeShares bool   `json:"include_shares,omitempty" jsonschema:"include the paid_for split for each expense"`
}

// Share is one participant of an expense.
type Share struct {
	Member string `json:"member" jsonschema:"member username, display name or user id"`
	Factor int    `json:"factor,omitempty" jsonschema:"weight of this member's share (default 1)"`
}

type addExpenseIn struct {
	HouseholdArg
	Name        string  `json:"name" jsonschema:"what was bought / paid"`
	Amount      float64 `json:"amount" jsonschema:"total amount in the household currency (positive)"`
	PaidBy      string  `json:"paid_by,omitempty" jsonschema:"member who paid (username, name or id); defaults to the current user"`
	PaidFor     []Share `json:"paid_for,omitempty" jsonschema:"members who share the cost; defaults to all household members equally"`
	Category    string  `json:"category,omitempty" jsonschema:"expense category name or id (see list_expense_categories)"`
	Date        string  `json:"date,omitempty" jsonschema:"YYYY-MM-DD or RFC 3339; defaults to now"`
	Description string  `json:"description,omitempty" jsonschema:"optional note"`
}

type expenseIDIn struct {
	ExpenseID int `json:"expense_id" jsonschema:"expense id"`
}

type overviewIn struct {
	HouseholdArg
	Frame    string `json:"frame,omitempty" jsonschema:"period length: day, week, month (default) or year"`
	Periods  int    `json:"periods,omitempty" jsonschema:"how many periods back to include (default 3, max 24)"`
	OnlyMine bool   `json:"only_mine,omitempty" jsonschema:"only the current user's share"`
}

var frames = map[string]int{"day": 0, "week": 1, "month": 2, "year": 3}

func findMember(members []kitchenowl.Member, ref string) (*kitchenowl.Member, error) {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if id, err := strconv.Atoi(ref); err == nil {
		for i := range members {
			if members[i].ID == id {
				return &members[i], nil
			}
		}
	}
	for i := range members {
		if strings.EqualFold(members[i].Username, ref) {
			return &members[i], nil
		}
	}
	var match *kitchenowl.Member
	for i := range members {
		if strings.EqualFold(members[i].Name, ref) {
			if match != nil {
				return nil, fmt.Errorf("member name %q is ambiguous; use the username", ref)
			}
			match = &members[i]
		}
	}
	if match != nil {
		return match, nil
	}
	labels := make([]string, 0, len(members))
	for _, m := range members {
		labels = append(labels, memberLabel(m))
	}
	return nil, fmt.Errorf("no household member %q; members: %s", ref, strings.Join(labels, ", "))
}

func findCategory(cats []kitchenowl.ExpenseCategory, ref string) (*kitchenowl.ExpenseCategory, error) {
	ref = strings.TrimSpace(ref)
	if id, err := strconv.Atoi(ref); err == nil {
		for i := range cats {
			if cats[i].ID == id {
				return &cats[i], nil
			}
		}
	}
	for i := range cats {
		if strings.EqualFold(cats[i].Name, ref) {
			return &cats[i], nil
		}
	}
	names := make([]string, 0, len(cats))
	for _, c := range cats {
		names = append(names, c.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no expense category %q; this household has no categories (create them in KitchenOwl) — omit category", ref)
	}
	return nil, fmt.Errorf("no expense category %q; available: %s", ref, strings.Join(names, ", "))
}

func memberNames(members []kitchenowl.Member) map[int]string {
	m := make(map[int]string, len(members))
	for _, mb := range members {
		m[mb.ID] = memberLabel(mb)
	}
	return m
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

func (t *toolset) registerExpenses(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_expenses",
		Description: "List household expenses, newest first (30 per page; use before_id to page). Filter by text, date range, category.",
		Annotations: readOnly("List expenses"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in listExpensesIn) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		f := kitchenowl.ExpenseFilter{Search: in.Search, StartAfterID: in.BeforeID, OnlyMine: in.OnlyMine}
		if in.From != "" { // upstream: endBeforeDate => date > value
			d, _, err := parseDateTime(in.From, t.Location)
			if err != nil {
				return nil, err
			}
			f.EndBeforeDate = ptr(kitchenowl.MillisOf(d.Add(-time.Millisecond)))
		}
		if in.To != "" { // upstream: startAfterDate => date < value
			d, dateOnly, err := parseDateTime(in.To, t.Location)
			if err != nil {
				return nil, err
			}
			if dateOnly {
				d = d.AddDate(0, 0, 1)
			}
			f.StartAfterDate = ptr(kitchenowl.MillisOf(d))
		}
		hh, err := c.Household(ctx, hid)
		if err != nil {
			return nil, err
		}
		if in.Category != "" {
			cats, err := c.ExpenseCategories(ctx, hid)
			if err != nil {
				return nil, err
			}
			cat, err := findCategory(cats, in.Category)
			if err != nil {
				return nil, err
			}
			f.CategoryIDs = []int{cat.ID}
		}
		es, err := c.Expenses(ctx, hid, f)
		if err != nil {
			return nil, err
		}
		names := memberNames(hh.Members)
		out := make([]expenseOut, 0, len(es))
		for _, e := range es {
			o := expenseOut{ID: e.ID, Name: e.Name, Amount: e.Amount, Description: e.Description,
				Date: e.Date.Time().In(t.Location).Format("2006-01-02 15:04"), PaidBy: names[e.PaidByID]}
			if e.Category != nil {
				o.Category = e.Category.Name
			}
			if in.IncludeShares {
				for _, p := range e.PaidFor {
					label := names[p.UserID]
					if p.Factor != 1 {
						label += fmt.Sprintf(" ×%d", p.Factor)
					}
					o.PaidFor = append(o.PaidFor, label)
				}
			}
			out = append(out, o)
		}
		res := map[string]any{"household_id": hid, "currency": hh.Currency, "expenses": out}
		if len(es) == 30 {
			res["next_before_id"] = es[len(es)-1].ID
		}
		return res, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "add_expense",
		Description: "Record an expense. By default the current user paid and the cost is split equally between all household members. " +
			"Use paid_for with factors for uneven splits.",
		Annotations: write("Add expense", false),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in addExpenseIn) (any, error) {
		name := strings.TrimSpace(in.Name)
		if name == "" {
			return nil, errors.New("name is required")
		}
		if in.Amount <= 0 || math.IsInf(in.Amount, 0) || math.IsNaN(in.Amount) {
			return nil, errors.New("amount must be a positive number")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		hh, err := c.Household(ctx, hid)
		if err != nil {
			return nil, err
		}
		if len(hh.Members) == 0 {
			return nil, errors.New("household has no members")
		}
		ei := kitchenowl.ExpenseInput{Name: name, Amount: round2(in.Amount), Description: strings.TrimSpace(in.Description)}
		var payer *kitchenowl.Member
		if in.PaidBy != "" {
			if payer, err = findMember(hh.Members, in.PaidBy); err != nil {
				return nil, err
			}
		} else {
			me, err := c.CurrentUser(ctx)
			if err != nil {
				return nil, err
			}
			if payer, err = findMember(hh.Members, strconv.Itoa(me.ID)); err != nil {
				return nil, fmt.Errorf("current user is not a member of household %d: %w", hid, err)
			}
		}
		ei.PaidBy = kitchenowl.ExpenseUser{ID: payer.ID}
		var split []string
		if len(in.PaidFor) == 0 {
			for _, m := range hh.Members {
				ei.PaidFor = append(ei.PaidFor, kitchenowl.ExpenseUser{ID: m.ID, Factor: 1})
				split = append(split, memberLabel(m))
			}
		} else {
			seen := map[int]bool{}
			for _, sh := range in.PaidFor {
				m, err := findMember(hh.Members, sh.Member)
				if err != nil {
					return nil, err
				}
				if seen[m.ID] {
					return nil, fmt.Errorf("member %s listed twice in paid_for", memberLabel(*m))
				}
				seen[m.ID] = true
				factor := sh.Factor
				if factor == 0 {
					factor = 1
				}
				if factor < 0 {
					return nil, errors.New("factor must be positive")
				}
				ei.PaidFor = append(ei.PaidFor, kitchenowl.ExpenseUser{ID: m.ID, Factor: factor})
				split = append(split, fmt.Sprintf("%s ×%d", memberLabel(*m), factor))
			}
		}
		if in.Category != "" {
			cats, err := c.ExpenseCategories(ctx, hid)
			if err != nil {
				return nil, err
			}
			cat, err := findCategory(cats, in.Category)
			if err != nil {
				return nil, err
			}
			ei.Category = &cat.ID
		}
		if in.Date != "" {
			d, dateOnly, err := parseDateTime(in.Date, t.Location)
			if err != nil {
				return nil, err
			}
			if dateOnly { // midday avoids the date shifting across time zones
				d = d.Add(12 * time.Hour)
			}
			ei.Date = ptr(kitchenowl.MillisOf(d))
		}
		e, err := c.AddExpense(ctx, hid, ei)
		if err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "expense_id": e.ID, "name": e.Name, "amount": e.Amount,
			"currency": hh.Currency, "paid_by": memberLabel(*payer), "split_between": split}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "delete_expense",
		Description: "Permanently delete an expense. Confirm with the user first.",
		Annotations: destructive("Delete expense"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in expenseIDIn) (any, error) {
		if err := c.DeleteExpense(ctx, in.ExpenseID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted_expense_id": in.ExpenseID}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_expense_categories",
		Description: "List expense categories (with monthly budget if set).",
		Annotations: readOnly("List expense categories"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in HouseholdArg) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		cats, err := c.ExpenseCategories(ctx, hid)
		if err != nil {
			return nil, err
		}
		type out struct {
			ID     int      `json:"id"`
			Name   string   `json:"name"`
			Budget *float64 `json:"budget,omitempty"`
		}
		res := make([]out, 0, len(cats))
		for _, ct := range cats {
			res = append(res, out{ID: ct.ID, Name: ct.Name, Budget: ct.Budget})
		}
		return map[string]any{"household_id": hid, "categories": res}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_expense_balances",
		Description: "Who owes whom: each member's balance (positive = is owed money, negative = owes money).",
		Annotations: readOnly("Expense balances"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in HouseholdArg) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		hh, err := c.Household(ctx, hid)
		if err != nil {
			return nil, err
		}
		type out struct {
			Member  string  `json:"member"`
			Balance float64 `json:"balance"`
		}
		res := make([]out, 0, len(hh.Members))
		for _, m := range hh.Members {
			res = append(res, out{Member: memberLabel(m), Balance: round2(m.ExpenseBalance)})
		}
		sort.Slice(res, func(i, j int) bool { return res[i].Balance > res[j].Balance })
		return map[string]any{"household_id": hid, "currency": hh.Currency, "balances": res}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_expense_overview",
		Description: "Spending totals per category for recent days/weeks/months/years.",
		Annotations: readOnly("Expense overview"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in overviewIn) (any, error) {
		frameName := strings.ToLower(strings.TrimSpace(in.Frame))
		if frameName == "" {
			frameName = "month"
		}
		frame, ok := frames[frameName]
		if !ok {
			return nil, errors.New("frame must be day, week, month or year")
		}
		periods := in.Periods
		if periods <= 0 {
			periods = 3
		}
		if periods > 24 {
			periods = 24
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		ov, err := c.ExpenseOverview(ctx, hid, frame, periods, in.OnlyMine)
		if err != nil {
			return nil, err
		}
		cats, err := c.ExpenseCategories(ctx, hid)
		if err != nil {
			return nil, err
		}
		catNames := map[string]string{"-1": "uncategorized"}
		for _, ct := range cats {
			catNames[strconv.Itoa(ct.ID)] = ct.Name
		}
		type period struct {
			PeriodsAgo int                `json:"periods_ago"`
			Total      float64            `json:"total"`
			ByCategory map[string]float64 `json:"by_category"`
		}
		res := []period{}
		for k, step := range ov {
			idx, err := strconv.Atoi(k)
			if err != nil {
				continue
			}
			p := period{PeriodsAgo: idx, ByCategory: map[string]float64{}}
			for cid, v := range step.ByCategory {
				name, ok := catNames[cid]
				if !ok {
					name = "category " + cid
				}
				p.ByCategory[name] = round2(p.ByCategory[name] + v)
				p.Total += v
			}
			p.Total = round2(p.Total)
			res = append(res, p)
		}
		sort.Slice(res, func(i, j int) bool { return res[i].PeriodsAgo < res[j].PeriodsAgo })
		return map[string]any{"household_id": hid, "frame": frameName, "periods": res}, nil
	}))
}
