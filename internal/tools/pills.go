package tools

import (
	"regexp"
	"strings"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
)

// KitchenOwl apps render "ingredient pills" in a recipe's Markdown description:
// "@ingredient_name" shows that recipe ingredient with its amount, and
// "@ingredient_name{300 g}" overrides the amount for that spot (scaled with the
// servings). Names are case-insensitive with "_" for spaces, and must belong to
// the recipe's own ingredients; anything else stays plain text. Cooking mode also
// lists each step's ingredients from its pills.
//
// The rules mirror the frontend (kitchenowl/lib/helpers/recipe_item_markdown_extension.dart):
// RecipeExplicitItemMarkdownSyntax and its item-name cleaning.
var (
	pillPattern = regexp.MustCompile(`@([^ \n.()\\/?*+,!%$#@^;:"=~{]+)(\{[^}]*\})?`)
	// upstream strips these characters from ingredient names before comparing
	// ("$" and "^" sit in its regex unescaped, i.e. as anchors, so they are kept)
	pillNameStrip = strings.NewReplacer("\n", "", ".", "", "(", "", ")", "", `\`, "", "/", "", "?", "", "*", "",
		"+", "", ",", "", "!", "", "%", "", "#", "", "@", "", ";", "", ":", "", `"`, "", "=", "", "~", "", "{", "")
)

// unmatchedPills returns the "@..." references in a description that match no
// ingredient of the recipe, so the agent can fix them (they render as plain text).
func unmatchedPills(description string, items []kitchenowl.Item) []string {
	known := map[string]bool{}
	for _, it := range items {
		known[strings.ToLower(pillNameStrip.Replace(it.Name))] = true
	}
	var bad []string
	seen := map[string]bool{}
	for _, m := range pillPattern.FindAllStringSubmatch(description, -1) {
		name := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(m[1], "_", " ")))
		if !known[name] && !seen[m[0]] {
			seen[m[0]] = true
			bad = append(bad, m[0])
		}
	}
	return bad
}

const pillHint = "These @references in the description match no ingredient of this recipe, so KitchenOwl shows them " +
	"as plain text. Write @ followed by the exact ingredient name with _ instead of spaces (case-insensitive), " +
	"e.g. @куриный_бульон or @куриный_бульон{500 мл}, and fix it with update_recipe."
