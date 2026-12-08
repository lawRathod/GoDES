package overlaycheck

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestMain turns a missing contract into a failure. `go test -run` silently
// passes when its regex matches nothing, so the contract suite sets
// OVERLAY_CONTRACT_SUITE=1 and every contract listed in the inventory must
// register by calling declareContract. There are no -test.list gates and no
// silent skips.
func TestMain(m *testing.M) {
	code := m.Run()
	if os.Getenv("OVERLAY_CONTRACT_SUITE") == "1" {
		want := contractTestNames()
		if !overlayPresent {
			want = stockContractTests
		}
		got := make([]string, 0, len(declaredContracts))
		for name := range declaredContracts {
			got = append(got, name)
		}
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			fmt.Fprintf(os.Stderr, "contract suite incomplete:\n  want %v\n  got  %v\n", want, got)
			if code == 0 {
				code = 1
			}
		}
	}
	os.Exit(code)
}

// TestDumpContractRegistry prints the inventory as JSON for the mutation gate.
// It is not a contract test and is selected by its own name.
func TestDumpContractRegistry(t *testing.T) {
	if os.Getenv("OVERLAY_DUMP_CONTRACTS") != "1" {
		return
	}
	rows := make([]recipeContract, len(recipeInventory))
	copy(rows, recipeInventory)
	sort.Slice(rows, func(i, j int) bool { return rows[i].Recipe < rows[j].Recipe })
	payload := struct {
		Recipes       []recipeContract `json:"recipes"`
		StockTests    []string         `json:"stock_tests"`
		ContractTests []string         `json:"contract_tests"`
	}{rows, stockContractTests, contractTestNames()}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", " ")
	if err := enc.Encode(payload); err != nil {
		t.Fatal(err)
	}
}

// TestOverlayContractInventory checks the inventory against the generator:
// every recipe ID exists, every row states a behaviour, and the committed
// contracts.md is current. Set UPDATE_CONTRACTS=1 to rewrite contracts.md.
func TestOverlayContractInventory(t *testing.T) {
	ids, err := generatorRecipeIDs()
	if err != nil {
		t.Fatal(err)
	}
	entry := recipeByID()
	if len(entry) != len(ids) {
		t.Errorf("inventory has %d recipes, generator has %d", len(entry), len(ids))
	}
	for _, id := range ids {
		row, ok := entry[id]
		if !ok {
			t.Errorf("generator recipe %q is missing from the inventory", id)
			continue
		}
		if strings.TrimSpace(row.Behaviour) == "" {
			t.Errorf("recipe %q has no behaviour description", id)
		}
		switch {
		case len(row.Tests) > 0 && row.Allowlist != "":
			t.Errorf("recipe %q is both covered and allowlisted", id)
		case len(row.Tests) == 0 && !row.BuildOnly && row.Allowlist == "":
			t.Errorf("recipe %q has no contract, no build-only mark, and no allowlist reason", id)
		}
	}
	for _, id := range ids[0:0] { // keep ids referenced for clarity
		_ = id
	}
	for id := range entry {
		if !contains(ids, id) {
			t.Errorf("inventory recipe %q no longer exists in the generator", id)
		}
	}
	for _, removed := range removedRecipes {
		if strings.TrimSpace(removed.Reason) == "" {
			t.Errorf("removed recipe %q has no proof", removed.Recipe)
		}
		if contains(ids, removed.Recipe) {
			t.Errorf("removed recipe %q is still in the generator", removed.Recipe)
		}
		if _, ok := entry[removed.Recipe]; ok {
			t.Errorf("removed recipe %q is still in the inventory", removed.Recipe)
		}
	}

	doc := renderContractsMarkdown()
	path := filepath.Join("contracts.md")
	if os.Getenv("UPDATE_CONTRACTS") == "1" {
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read contracts.md (run UPDATE_CONTRACTS=1 go test -run TestOverlayContractInventory .): %v", err)
	}
	if string(have) != doc {
		t.Errorf("contracts.md is stale (run UPDATE_CONTRACTS=1 go test -run TestOverlayContractInventory .)")
	}
}

func generatorRecipeIDs() ([]string, error) {
	cmd := exec.Command("python3", "-I", filepath.Join("..", "mkpatch.py"), "--list-recipes")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("mkpatch.py --list-recipes: %w", err)
	}
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		id := strings.SplitN(line, "\t", 2)[0]
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

func renderContractsMarkdown() string {
	var b strings.Builder
	b.WriteString("# Overlay recipe contracts\n\n")
	b.WriteString("Generated from `contracts.go` (set `UPDATE_CONTRACTS=1` and run\n")
	b.WriteString("`go test -run TestOverlayContractInventory .` to rewrite it).\n\n")
	b.WriteString("Every recipe `mkpatch.py --list-recipes` prints appears exactly once, except\n")
	b.WriteString("recipes recorded as removed below. A contract test asserts the observable\n")
	b.WriteString("result the recipe exists for; a\n")
	b.WriteString("build-only recipe is a compile prerequisite whose omission fails the\n")
	b.WriteString("overlay build; an allowlisted recipe has a stated reason why no test can\n")
	b.WriteString("distinguish its absence. The mutation gate (`mutation_gate.py`) omits one\n")
	b.WriteString("recipe at a time and requires a declared contract failure, a build\n")
	b.WriteString("failure, or an allowlist entry.\n\n")

	if len(removedRecipes) > 0 {
		b.WriteString("## Removed recipes\n\n")
		b.WriteString("These recipes are not in the generator because the seam's invariants make\n")
		b.WriteString("their branch unreachable. The proof is part of the record, not a silent\n")
		b.WriteString("deletion.\n\n")
		b.WriteString("| Recipe | Why it was removed |\n")
		b.WriteString("| --- | --- |\n")
		for _, removed := range removedRecipes {
			fmt.Fprintf(&b, "| `%s` | %s |\n", removed.Recipe, removed.Reason)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Recipes\n\n")
	b.WriteString("| Recipe | Behaviour | Contract test(s) |\n")
	b.WriteString("| --- | --- | --- |\n")
	for _, row := range recipeInventory {
		cover := ""
		switch {
		case len(row.Tests) > 0:
			cover = strings.Join(row.Tests, "<br>")
		case row.BuildOnly:
			cover = "build-only"
		default:
			cover = "allowlisted: " + row.Allowlist
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", row.Recipe, row.Behaviour, cover)
	}

	names := contractTestNames()
	byTest := map[string][]string{}
	for _, row := range recipeInventory {
		for _, test := range row.Tests {
			byTest[test] = append(byTest[test], row.Recipe)
		}
	}
	b.WriteString("\n## Contracts\n\n")
	b.WriteString("| Contract | Recipes |\n")
	b.WriteString("| --- | --- |\n")
	for _, name := range names {
		recipes := byTest[name]
		sort.Strings(recipes)
		quoted := make([]string, len(recipes))
		for i, r := range recipes {
			quoted[i] = "`" + r + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s |\n", name, strings.Join(quoted, "<br>"))
	}
	return b.String()
}
