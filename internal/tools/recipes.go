package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

// Ingredient is a recipe ingredient as exchanged with Claude.
type Ingredient struct {
	Name        string `json:"name" jsonschema:"ingredient = catalog item name without quantity, in the household language, e.g. 'Мука', 'Яйца' (or 'Flour', 'Eggs'). Items are shared with shopping lists; use search_items when unsure"`
	Description string `json:"description,omitempty" jsonschema:"quantity and notes, e.g. '200 g', '2 large', '1 tbsp, chopped'"`
	Optional    bool   `json:"optional,omitempty" jsonschema:"true if the ingredient is optional"`
	NewItem     bool   `json:"new_item,omitempty" jsonschema:"set true only to create a NEW catalog item when no existing item fits (after a needs_choice answer)"`
	Icon        string `json:"icon,omitempty" jsonschema:"icon (see get_item_options) for a new item, or to fill in an existing item that has none (existing icons are never replaced); in results: the item's icon"`
	Category    string `json:"category,omitempty" jsonschema:"category name or id (see get_item_options) for a new item, or to fill in an existing item that has none"`
}

func (i Ingredient) spec() ItemSpec {
	return ItemSpec{Name: i.Name, NewItem: i.NewItem, Icon: i.Icon, Category: i.Category}
}

type recipeSummary struct {
	ID       int      `json:"id"`
	Name     string   `json:"name"`
	Tags     []string `json:"tags,omitempty"`
	Time     int      `json:"time_minutes,omitempty"`
	Yields   int      `json:"yields,omitempty"`
	Planned  bool     `json:"planned,omitempty"`
	ItemsCnt int      `json:"ingredient_count"`
}

type recipeOut struct {
	ID           int          `json:"id"`
	HouseholdID  int          `json:"household_id"`
	Name         string       `json:"name"`
	Description  string       `json:"description"`
	Ingredients  []Ingredient `json:"ingredients"`
	Tags         []string     `json:"tags"`
	Time         int          `json:"time_minutes,omitempty"`
	PrepTime     int          `json:"prep_time_minutes,omitempty"`
	CookTime     int          `json:"cook_time_minutes,omitempty"`
	Yields       int          `json:"yields,omitempty"`
	Source       string       `json:"source,omitempty"`
	Photo        string       `json:"photo,omitempty"`
	Visibility   string       `json:"visibility"`
	PlannedDates []string     `json:"planned_dates,omitempty"`
}

var visibilityNames = []string{"private", "link", "public"}

func visibilityName(v int) string {
	if v >= 0 && v < len(visibilityNames) {
		return visibilityNames[v]
	}
	return fmt.Sprint(v)
}

func visibilityValue(s string) (*int, error) {
	if s == "" {
		return nil, nil
	}
	for i, n := range visibilityNames {
		if strings.EqualFold(s, n) {
			return ptr(i), nil
		}
	}
	return nil, fmt.Errorf("visibility must be one of %s", strings.Join(visibilityNames, ", "))
}

func tagNames(ts []kitchenowl.Tag) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

func summarize(rs []kitchenowl.Recipe) []recipeSummary {
	out := make([]recipeSummary, 0, len(rs))
	for _, r := range rs {
		out = append(out, recipeSummary{ID: r.ID, Name: r.Name, Tags: tagNames(r.Tags), Time: r.Time,
			Yields: r.Yields, Planned: r.Planned, ItemsCnt: len(r.Items)})
	}
	return out
}

func toRecipeOut(r *kitchenowl.Recipe) recipeOut {
	o := recipeOut{ID: r.ID, HouseholdID: r.HouseholdID, Name: r.Name, Description: r.Description,
		Tags: tagNames(r.Tags), Time: r.Time, PrepTime: r.PrepTime, CookTime: r.CookTime, Yields: r.Yields,
		Source: r.Source, Photo: r.Photo, Visibility: visibilityName(r.Visibility), Ingredients: []Ingredient{}}
	for _, it := range r.Items {
		o.Ingredients = append(o.Ingredients, Ingredient{Name: it.Name, Description: it.Description, Optional: it.Optional, Icon: it.Icon})
	}
	for _, d := range r.PlannedCookingDates {
		if s := formatPlannerDate(d); s != "" {
			o.PlannedDates = append(o.PlannedDates, s)
		}
	}
	return o
}

func toItemInputs(in []Ingredient) (*[]kitchenowl.RecipeItemInput, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]kitchenowl.RecipeItemInput, 0, len(in))
	seen := map[string]bool{}
	for _, i := range in {
		name := strings.TrimSpace(i.Name)
		if name == "" {
			return nil, errors.New("every ingredient needs a name")
		}
		key := strings.ToLower(name)
		if seen[key] {
			return nil, fmt.Errorf("ingredient %q is listed twice; KitchenOwl keeps one entry per item, merge the quantities into one description", name)
		}
		seen[key] = true
		out = append(out, kitchenowl.RecipeItemInput{Name: name, Description: strings.TrimSpace(i.Description), Optional: i.Optional})
	}
	return &out, nil
}

// ---- inputs -----------------------------------------------------------------

type listRecipesIn struct {
	HouseholdArg
	Tags []string `json:"tags,omitempty" jsonschema:"only recipes having at least one of these tags"`
}

type searchRecipesIn struct {
	HouseholdArg
	Query string `json:"query" jsonschema:"text to fuzzy-match against recipe names"`
}

type recipeIDIn struct {
	RecipeID int `json:"recipe_id" jsonschema:"recipe id"`
}

type recipeFields struct {
	Description string       `json:"description,omitempty" jsonschema:"instructions / steps in Markdown (KitchenOwl renders Markdown). Numbered steps work well. Reference this recipe's ingredients with @name (name lowercase, _ for spaces, e.g. @куриный_бульон): the app shows the ingredient with its amount; @name{300 g} shows another amount for that step (scaled with servings)"`
	Ingredients []Ingredient `json:"ingredients,omitempty" jsonschema:"ingredients; on update this REPLACES the whole ingredient list"`
	Tags        []string     `json:"tags,omitempty" jsonschema:"tag names, created if missing (e.g. 'dinner', 'vegetarian'); on update this REPLACES all tags"`
	Time        *int         `json:"time_minutes,omitempty" jsonschema:"total time in minutes"`
	PrepTime    *int         `json:"prep_time_minutes,omitempty" jsonschema:"preparation time in minutes"`
	CookTime    *int         `json:"cook_time_minutes,omitempty" jsonschema:"cooking time in minutes"`
	Yields      *int         `json:"yields,omitempty" jsonschema:"number of servings"`
	Source      string       `json:"source,omitempty" jsonschema:"source URL or attribution"`
	PhotoURL    string       `json:"photo_url,omitempty" jsonschema:"http(s) URL of a photo; KitchenOwl downloads and stores it"`
	Visibility  string       `json:"visibility,omitempty" jsonschema:"private (default), link (anyone with the link) or public"`
}

type createRecipeIn struct {
	HouseholdArg
	Name string `json:"name" jsonschema:"recipe name"`
	recipeFields
}

type updateRecipeIn struct {
	RecipeID int    `json:"recipe_id" jsonschema:"id of the recipe to update"`
	Name     string `json:"name,omitempty" jsonschema:"new name"`
	recipeFields
}

type importRecipeIn struct {
	HouseholdArg
	URL       string   `json:"url" jsonschema:"web page of the recipe"`
	Save      bool     `json:"save,omitempty" jsonschema:"true to save the imported recipe right away; false (default) only returns a preview that you can adjust and pass to create_recipe"`
	ExtraTags []string `json:"extra_tags,omitempty" jsonschema:"tags to add when saving"`
}

func (f recipeFields) toInput() (kitchenowl.RecipeInput, error) {
	in := kitchenowl.RecipeInput{
		Description: nonEmpty(f.Description), Time: f.Time, CookTime: f.CookTime, PrepTime: f.PrepTime,
		Yields: f.Yields, Source: nonEmpty(f.Source), Photo: nonEmpty(f.PhotoURL),
	}
	for _, p := range []*int{f.Time, f.CookTime, f.PrepTime, f.Yields} {
		if p != nil && *p < 0 {
			return in, errors.New("times and yields must not be negative")
		}
	}
	if f.PhotoURL != "" {
		if u, err := url.Parse(f.PhotoURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return in, errors.New("photo_url must be an http(s) URL")
		}
	}
	var err error
	if in.Visibility, err = visibilityValue(f.Visibility); err != nil {
		return in, err
	}
	if f.Tags != nil {
		tags := make([]string, 0, len(f.Tags))
		for _, tg := range f.Tags {
			if tg = strings.TrimSpace(tg); tg != "" {
				tags = append(tags, tg)
			}
		}
		in.Tags = &tags
	}
	return in, nil
}

// ingredients resolves recipe ingredients against the household catalog. When
// any name is unknown it returns the needs_choice entries and writes nothing;
// otherwise it creates requested new items, fills in missing icons/categories of
// existing ones and returns the recipe items using canonical catalog names.
// A nil slice means "leave ingredients unchanged".
func (t *toolset) ingredients(ctx context.Context, c *kitchenowl.Client, hid int, in []Ingredient) (*[]kitchenowl.RecipeItemInput, []choice, *catalogNotes, error) {
	notes := &catalogNotes{}
	if in == nil {
		return nil, nil, notes, nil
	}
	k, err := loadCatalog(ctx, c, hid)
	if err != nil {
		return nil, nil, nil, err
	}
	res := make([]resolution, len(in))
	canonical := make([]Ingredient, len(in))
	var needs []choice
	for i, ing := range in {
		if strings.TrimSpace(ing.Name) == "" {
			return nil, nil, nil, errors.New("every ingredient needs a name")
		}
		if res[i], err = k.resolve(ctx, ing.spec()); err != nil {
			return nil, nil, nil, err
		}
		canonical[i] = ing
		switch {
		case res[i].choice != nil:
			needs = append(needs, *res[i].choice)
		case res[i].item != nil:
			canonical[i].Name = res[i].item.Name
		}
	}
	if len(needs) > 0 {
		return nil, needs, nil, nil
	}
	items, err := toItemInputs(canonical) // duplicate check on canonical names, before any write
	if err != nil {
		return nil, nil, nil, err
	}
	for i, ing := range in {
		it := res[i].item
		switch {
		case res[i].create:
			if it = k.lookup(ing.Name); it == nil { // may have been created by an earlier entry
				if it, err = k.create(ctx, ing.spec()); err != nil {
					return nil, nil, nil, err
				}
				notes.created = append(notes.created, k.ref(*it))
			}
		case res[i].fill != nil && !notes.seen[it.ID]:
			if it, err = k.fill(ctx, it, res[i].fill); err != nil {
				return nil, nil, nil, err
			}
			notes.filled = append(notes.filled, k.ref(*it))
		}
		notes.used(k, *it)
	}
	return items, nil, notes, nil
}

// notSaved is the result when ingredients need the agent's choice first.
func notSaved(needs []choice) map[string]any {
	return map[string]any{"saved": false, "needs_choice": needs, "hint": choiceHint +
		" The recipe was not saved; call again with corrected ingredient names."}
}

func savedRecipe(r *kitchenowl.Recipe, notes *catalogNotes) map[string]any {
	out := map[string]any{"saved": true, "recipe": toRecipeOut(r)}
	notes.apply(out)
	if bad := unmatchedPills(r.Description, r.Items); len(bad) > 0 {
		out["unmatched_ingredient_refs"] = bad
		out["ingredient_ref_hint"] = pillHint
	}
	return out
}

// ---- registration -------------------------------------------------------------

func (t *toolset) registerRecipes(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_recipes",
		Description: "List recipes of a household (id, name, tags, time, servings). Optionally filter by tags.",
		Annotations: readOnly("List recipes"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in listRecipesIn) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		var rs []kitchenowl.Recipe
		if len(in.Tags) > 0 {
			rs, err = c.RecipesByTags(ctx, hid, in.Tags)
		} else {
			rs, err = c.Recipes(ctx, hid)
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "count": len(rs), "recipes": summarize(rs)}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "search_recipes",
		Description: "Fuzzy-search recipes by name in a household (max 10 results). Use get_recipe for details.",
		Annotations: readOnly("Search recipes"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in searchRecipesIn) (any, error) {
		if strings.TrimSpace(in.Query) == "" {
			return nil, errors.New("query must not be empty")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		rs, err := c.SearchRecipes(ctx, hid, in.Query)
		if err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "recipes": summarize(rs)}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_recipe",
		Description: "Get a recipe with its ingredients, instructions (Markdown), tags, times and planned dates.",
		Annotations: readOnly("Get recipe"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in recipeIDIn) (any, error) {
		r, err := c.Recipe(ctx, in.RecipeID)
		if err != nil {
			return nil, err
		}
		return toRecipeOut(r), nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "create_recipe",
		Description: "Create a recipe in KitchenOwl. Put instructions in `description` (Markdown); mention ingredients " +
			"there as @name or @name{amount} (see the description field) so the app shows them as ingredient pills. " +
			"Each ingredient is a catalog item name plus a description holding the quantity, e.g. {name: 'Мука', description: '200 g'}. " +
			"Ingredient names must exist in the household's item catalog (its language); unknown names make the call return " +
			"needs_choice with similar items and nothing is saved: retry with exact candidate names or new_item=true + icon. " +
			"icon/category on an existing item only fill in what it lacks. " +
			"Check search_recipes first to avoid duplicate recipes.",
		Annotations: write("Create recipe", false),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in createRecipeIn) (any, error) {
		if strings.TrimSpace(in.Name) == "" {
			return nil, errors.New("name is required")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		ri, err := in.toInput()
		if err != nil {
			return nil, err
		}
		items, needs, notes, err := t.ingredients(ctx, c, hid, in.Ingredients)
		if err != nil {
			return nil, err
		}
		if len(needs) > 0 {
			return notSaved(needs), nil
		}
		ri.Items = items
		ri.Name = ptr(strings.TrimSpace(in.Name))
		r, err := c.CreateRecipe(ctx, hid, ri)
		if err != nil {
			return nil, err
		}
		return savedRecipe(r, notes), nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "update_recipe",
		Description: "Update a recipe. Only the given fields change, but `ingredients` and `tags` REPLACE the whole list " +
			"when provided: call get_recipe first and send the complete, edited list. Ingredient names follow the same " +
			"catalog rules as create_recipe (needs_choice => nothing changed).",
		Annotations: write("Update recipe", true),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in updateRecipeIn) (any, error) {
		ri, err := in.toInput()
		if err != nil {
			return nil, err
		}
		notes := &catalogNotes{}
		if in.Ingredients != nil {
			cur, err := c.Recipe(ctx, in.RecipeID)
			if err != nil {
				return nil, err
			}
			var needs []choice
			if ri.Items, needs, notes, err = t.ingredients(ctx, c, cur.HouseholdID, in.Ingredients); err != nil {
				return nil, err
			}
			if len(needs) > 0 {
				return notSaved(needs), nil
			}
		}
		ri.Name = nonEmpty(strings.TrimSpace(in.Name))
		r, err := c.UpdateRecipe(ctx, in.RecipeID, ri)
		if err != nil {
			return nil, err
		}
		return savedRecipe(r, notes), nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "delete_recipe",
		Description: "Permanently delete a recipe. Confirm with the user first.",
		Annotations: destructive("Delete recipe"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in recipeIDIn) (any, error) {
		if err := c.DeleteRecipe(ctx, in.RecipeID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted_recipe_id": in.RecipeID}, nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "import_recipe_from_url",
		Description: "Import a recipe from a web page using KitchenOwl's scraper. By default returns a preview " +
			"(name, ingredients, instructions) without saving; set save=true to store it directly. Ingredients are matched " +
			"against the household item catalog; unmatched ones are listed in needs_choice (with save=true nothing is saved " +
			"then: fix the names and use create_recipe).",
		Annotations: &mcp.ToolAnnotations{Title: "Import recipe from URL", DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)},
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in importRecipeIn) (any, error) {
		u, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errors.New("url must be an absolute http(s) URL")
		}
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		// load the catalog first so it reflects the state before importing
		k, err := loadCatalog(ctx, c, hid)
		if err != nil {
			return nil, err
		}
		res, err := c.ScrapeRecipe(ctx, hid, u.String())
		if err != nil {
			if kitchenowl.IsStatus(err, 400) {
				return nil, fmt.Errorf("KitchenOwl could not parse this page (unsupported website); read the page yourself and use create_recipe instead (%w)", err)
			}
			return nil, err
		}
		preview := scrapedToFields(res, u.String())
		preview.Tags = append(preview.Tags, in.ExtraTags...)
		needs := []choice{}
		notes := &catalogNotes{}
		for i, ing := range preview.Ingredients {
			if it := k.lookup(ing.Name); it != nil {
				preview.Ingredients[i].Name, preview.Ingredients[i].Icon = it.Name, it.Icon
				notes.used(k, *it)
			} else {
				needs = append(needs, k.choiceFor(ctx, ing.Name))
			}
		}
		// different scraped lines can map to the same catalog item ("Соль", "соль.")
		preview.Ingredients = mergeIngredients(preview.Ingredients)
		if !in.Save || len(needs) > 0 {
			out := map[string]any{"saved": false, "household_id": hid, "name": res.Recipe.Name, "recipe": preview,
				"next_step": "review/adjust and call create_recipe, or call again with save=true"}
			if len(needs) > 0 {
				out["needs_choice"] = needs
				out["next_step"] = "map the needs_choice ingredients to catalog items (or new_item=true + icon) and call create_recipe with the adjusted recipe"
			}
			notes.apply(out)
			return out, nil
		}
		ri, err := preview.toInput()
		if err != nil {
			return nil, err
		}
		if ri.Items, err = toItemInputs(preview.Ingredients); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(res.Recipe.Name)
		if name == "" {
			name = u.Host
		}
		ri.Name = &name
		if ri.Description == nil {
			ri.Description = ptr("")
		}
		r, err := c.CreateRecipe(ctx, hid, ri)
		if err != nil {
			return nil, err
		}
		return savedRecipe(r, notes), nil
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_tags",
		Description: "List the recipe tags used in a household.",
		Annotations: readOnly("List recipe tags"),
	}, handler(t, func(ctx context.Context, c *kitchenowl.Client, in HouseholdArg) (any, error) {
		hid, err := t.household(ctx, c, in.HouseholdID)
		if err != nil {
			return nil, err
		}
		ts, err := c.Tags(ctx, hid)
		if err != nil {
			return nil, err
		}
		return map[string]any{"household_id": hid, "tags": tagNames(ts)}, nil
	}))
}

// mergeIngredients combines ingredients that refer to the same item
// (normalized name), joining their descriptions; order of first occurrence is kept.
func mergeIngredients(in []Ingredient) []Ingredient {
	out := make([]Ingredient, 0, len(in))
	seen := map[string]int{}
	for _, ing := range in {
		key := normalize(ing.Name)
		i, ok := seen[key]
		if !ok {
			seen[key] = len(out)
			out = append(out, ing)
			continue
		}
		if d := strings.TrimSpace(ing.Description); d != "" {
			out[i].Description = strings.TrimPrefix(out[i].Description+", "+d, ", ")
		}
		out[i].Optional = out[i].Optional && ing.Optional
		if out[i].Icon == "" {
			out[i].Icon = ing.Icon
		}
	}
	return out
}

// scrapedToFields converts a scrape result into create_recipe fields.
func scrapedToFields(res *kitchenowl.ScrapeResult, source string) recipeFields {
	r := res.Recipe
	f := recipeFields{Description: r.Description, Source: r.Source, PhotoURL: r.Photo, Tags: r.TagNames()}
	if f.Source == "" {
		f.Source = source
	}
	if !strings.HasPrefix(f.PhotoURL, "http://") && !strings.HasPrefix(f.PhotoURL, "https://") {
		f.PhotoURL = ""
	}
	for _, p := range []struct {
		v   int
		dst **int
	}{{r.Time, &f.Time}, {r.PrepTime, &f.PrepTime}, {r.CookTime, &f.CookTime}, {r.Yields, &f.Yields}} {
		if p.v > 0 {
			*p.dst = ptr(p.v)
		}
	}
	seen := map[string]int{}
	add := func(name, desc string, optional bool) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		key := normalize(name)
		if i, ok := seen[key]; ok { // merge duplicates
			if desc != "" {
				f.Ingredients[i].Description = strings.TrimPrefix(f.Ingredients[i].Description+", "+desc, ", ")
			}
			return
		}
		seen[key] = len(f.Ingredients)
		f.Ingredients = append(f.Ingredients, Ingredient{Name: name, Description: strings.TrimSpace(desc), Optional: optional})
	}
	if len(r.Items) > 0 { // LLM fallback scraper puts items inside the recipe
		for _, it := range r.Items {
			add(it.Name, it.Description, it.Optional)
		}
		return f
	}
	lines := make([]string, 0, len(res.Items))
	for line := range res.Items {
		lines = append(lines, line)
	}
	sort.Strings(lines) // map order is random; keep output deterministic
	for _, line := range lines {
		if it := res.Items[line]; it != nil {
			add(it.Name, it.Description, it.Optional)
		} else {
			add(line, "", false)
		}
	}
	return f
}
