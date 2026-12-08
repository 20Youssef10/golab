package mcpserver_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// C12 single-source guard: the registered tool count (tools/list), the
// docs-site YAML inventory, and every current-state count claim in the
// skill/docs mirrors must agree. Historical mentions (e.g. a skill's
// version-history line describing the older 42-tool surface) deliberately
// do not match these patterns, which target present-tense claims.
func TestToolCountSingleSource(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	actual := len(res.Tools)

	root := filepath.Join("..", "..")
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(b)
	}

	// docs-site YAML: item count and its (N tools) comment must match.
	yml := read("docs-site/_data/mcp-tools.yml")
	if n := strings.Count(yml, "  - name: "); n != actual {
		t.Errorf("mcp-tools.yml items = %d, tools/list = %d", n, actual)
	}
	assertCountsIn(t, "docs-site/_data/mcp-tools.yml", yml, actual, `\((\d+) tools;`)

	// Current-state claim patterns per file. Every match must equal actual.
	patterns := []string{
		`\*\*(\d+) tools\*\*`,
		`\*\*same (\d+) tools\*\*`,
		`same (\d+) tools`,
		`all (\d+) tools`,
		`show (\d+) tools`,
		`confirm (\d+) tools appear`,
		`(\d+) tools should appear`,
		`(\d+) colab_\* tools`,
		"flags, (\\d+) tools and",
		`exposes (\d+) allow-listed`,
		`\((\d+) tools\)`,
		"(\\d+) `colab_\\*` tools",
	}
	files := []string{
		".agents/skills/colab-mcp/SKILL.md",
		".agents/skills/colab-mcp/references/tools.md",
		".agents/skills/colab-mcp/references/client-config.md",
		".agents/skills/golab-operations/SKILL.md",
		".agents/skills/golab-operations/references/command-map.md",
		"internal/agentinstall/skills/colab-mcp/SKILL.md",
		"internal/agentinstall/skills/colab-mcp/references/tools.md",
		"internal/agentinstall/skills/colab-mcp/references/client-config.md",
		"internal/agentinstall/skills/golab-operations/SKILL.md",
		"internal/agentinstall/skills/golab-operations/references/command-map.md",
		"internal/mcpserver/docs/USAGE.md",
		"internal/mcpserver/docs/SKILL.md",
		"docs-site/pages/mcp.md",
		"docs-site/_data/nav.yml",
		"docs/USAGE.md",
	}
	for _, rel := range files {
		assertCountsIn(t, rel, read(rel), actual, patterns...)
	}

	// The registered names themselves must be exactly the YAML inventory.
	var listed []string
	for _, tool := range res.Tools {
		listed = append(listed, tool.Name)
	}
	for _, name := range listed {
		// Normalise CRLF: a Windows checkout may store the YAML with CRLF
		// endings, which must not hide a present inventory entry.
		if !strings.Contains(strings.ReplaceAll(yml, "\r\n", "\n"), "  - name: "+name+"\n") {
			t.Errorf("tool %s missing from mcp-tools.yml", name)
		}
	}
}

func assertCountsIn(t *testing.T, rel, content string, actual int, patterns ...string) {
	t.Helper()
	matched := 0
	for _, pat := range patterns {
		re := regexp.MustCompile(pat)
		for _, m := range re.FindAllStringSubmatch(content, -1) {
			matched++
			n, err := strconv.Atoi(m[1])
			if err != nil || n != actual {
				t.Errorf("%s: count claim %q (%s) != tools/list count %d", rel, m[0], pat, actual)
			}
		}
	}
	if matched == 0 {
		t.Errorf("%s: no tool-count claim matched (test patterns stale?)", rel)
	}
}
