package agentinstall

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

// These tests are new behaviour for the MCP-install feature. They are written
// first (RED) against the API below, then the package is implemented to GREEN.

func boolPtr(v bool) *bool { return &v }

// absBin mirrors production's absoluteBin for test expectations: on POSIX the
// literal path is already absolute, but on Windows filepath.Abs attaches the
// current drive (e.g. /opt/golab-mcp -> D:\opt\golab-mcp).
func absBin(t *testing.T, bin string) string {
	t.Helper()
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", bin, err)
	}
	return abs
}

func newTestInstaller(t *testing.T) (*Installer, string, string, *int) {
	t.Helper()
	home := t.TempDir()
	project := t.TempDir()
	i := New(home, project, SkillsFS())
	syncCalls := 0
	i.DirSync = func(string) error { syncCalls++; return nil }
	return i, home, project, &syncCalls
}

func readMap(t *testing.T, p string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse %s: %v (%s)", p, err, b)
	}
	return m
}

func nested(t *testing.T, m map[string]any, keys ...string) map[string]any {
	t.Helper()
	cur := m
	for _, k := range keys {
		next, ok := cur[k].(map[string]any)
		if !ok {
			t.Fatalf("key %q missing/not object in %v", k, cur)
		}
		cur = next
	}
	return cur
}

func mcpPath(home, project, agent string) string {
	switch agent {
	case "opencode":
		return filepath.Join(home, ".config", "opencode", "opencode.json")
	case "claude-code":
		return filepath.Join(home, ".claude.json")
	case "cursor":
		return filepath.Join(home, ".cursor", "mcp.json")
	case "gemini":
		return filepath.Join(home, ".gemini", "settings.json")
	case "codex":
		return filepath.Join(home, ".codex", "config.toml")
	case "vscode":
		return filepath.Join(project, ".vscode", "mcp.json")
	}
	return ""
}

// TestInstallMCPAllAgentsAuto verifies that one call writes the documented,
// transport-aware config shape for every supported agent, that unrelated keys
// survive, that env is always empty, and that a .bak plus a mode-preserving
// atomic rename is used.
func TestInstallMCPAllAgentsAuto(t *testing.T) {
	i, home, project, syncCalls := newTestInstaller(t)
	const bin = "/opt/golab"
	wantBin := absBin(t, bin)

	res, err := i.InstallMCP(MCPRequest{
		Agents:    []string{"all"},
		GolabBin:  bin,
		Transport: "stdio",
		Mode:      "auto",
		DryRun:    boolPtr(false),
	})
	if err != nil {
		t.Fatalf("InstallMCP: %v", err)
	}
	if len(res.Targets) != len(AllAgentsList()) {
		t.Fatalf("targets = %d, want %d", len(res.Targets), len(AllAgentsList()))
	}
	for _, agent := range AllAgentsList() {
		p := mcpPath(home, project, string(agent))
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s config not written: %v", agent, err)
		}
	}
	if *syncCalls == 0 {
		t.Error("atomic rename did not sync the parent directory")
	}

	// opencode uses mcp.<server> with a command array (golab binary plus the
	// embedded `mcp --transport stdio` args) and an empty environment.
	oc := nested(t, readMap(t, mcpPath(home, project, "opencode")), "mcp", "golab")
	if oc["type"] != "local" {
		t.Errorf("opencode type = %v", oc["type"])
	}
	cmd, ok := oc["command"].([]any)
	if !ok || len(cmd) != 4 || cmd[0] != wantBin || cmd[1] != "mcp" || cmd[2] != "--transport" || cmd[3] != "stdio" {
		t.Errorf("opencode command = %v", oc["command"])
	}
	if env, ok := oc["environment"].(map[string]any); !ok || len(env) != 0 {
		t.Errorf("opencode environment must be empty, got %v", oc["environment"])
	}

	// The other clients use command + args + env.
	for _, agent := range []Agent{AgentClaudeCode, AgentCursor, AgentGemini, AgentVSCode} {
		p := mcpPath(home, project, string(agent))
		m := readMap(t, p)
		var entry map[string]any
		switch agent {
		case AgentVSCode:
			entry = nested(t, m, "servers", "golab")
		default:
			entry = nested(t, m, "mcpServers", "golab")
		}
		if entry["command"] != wantBin {
			t.Errorf("%s command = %v", agent, entry["command"])
		}
		args, _ := entry["args"].([]any)
		if len(args) != 3 || args[0] != "mcp" || args[1] != "--transport" || args[2] != "stdio" {
			t.Errorf("%s args = %v", agent, entry["args"])
		}
		if env, ok := entry["env"].(map[string]any); !ok || len(env) != 0 {
			t.Errorf("%s env must be empty, got %v", agent, entry["env"])
		}
	}

	// codex uses a TOML section.
	toml, err := os.ReadFile(mcpPath(home, project, "codex"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(toml)
	for _, want := range []string{"[mcp_servers.golab]", "command = " + tomlQuote(wantBin), `"mcp", "--transport", "stdio"`, "env = {}"} {
		if !strings.Contains(s, want) {
			t.Errorf("codex config missing %q:\n%s", want, s)
		}
	}
}

// TestInstallMCPHTTPTransportUsesNativeRemoteSpecs verifies HTTP transport
// writes each client's native remote-URL entry — never a spawned command,
// because a client given "command" expects JSON-RPC over stdio and would
// hang against an HTTP listener. Stdio entries are unaffected (covered by
// TestInstallMCPAllAgentsAuto).
func TestInstallMCPHTTPTransportUsesNativeRemoteSpecs(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	const bin = "/bin/golab"
	const wantURL = "http://127.0.0.1:9090/mcp"
	_, err := i.InstallMCP(MCPRequest{
		Agents:    []string{"all"},
		GolabBin:  bin,
		Transport: "http",
		Addr:      "127.0.0.1:9090",
		Mode:      "auto",
		DryRun:    boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent string
		path  []string // nested keys above "golab"
	}{
		{"opencode", []string{"mcp"}},
		{"claude-code", []string{"mcpServers"}},
		{"cursor", []string{"mcpServers"}},
		{"vscode", []string{"servers"}},
	} {
		entry := nested(t, readMap(t, mcpPath(home, project, tc.agent)), append(tc.path, "golab")...)
		if _, has := entry["command"]; has {
			t.Errorf("%s http entry must not spawn a command: %v", tc.agent, entry)
		}
		if _, has := entry["args"]; has {
			t.Errorf("%s http entry must not carry args: %v", tc.agent, entry)
		}
		if entry["url"] != wantURL {
			t.Errorf("%s url = %v, want %s", tc.agent, entry["url"], wantURL)
		}
		wantType := "http"
		if tc.agent == "opencode" {
			wantType = "remote"
		}
		if entry["type"] != wantType {
			t.Errorf("%s type = %v, want %s", tc.agent, entry["type"], wantType)
		}
	}
	// Gemini spells the remote URL httpUrl with no type/command.
	gem := nested(t, readMap(t, mcpPath(home, project, "gemini")), "mcpServers", "golab")
	if gem["httpUrl"] != wantURL {
		t.Errorf("gemini httpUrl = %v, want %s (entry %v)", gem["httpUrl"], wantURL, gem)
	}
	if _, has := gem["command"]; has {
		t.Errorf("gemini http entry must not spawn a command: %v", gem)
	}
	// Codex is TOML: a url key only, no command/args.
	tomlBytes, err := os.ReadFile(mcpPath(home, project, "codex"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(tomlBytes)
	if !strings.Contains(s, `url = "`+wantURL+`"`) {
		t.Errorf("codex http config missing url:\n%s", s)
	}
	if strings.Contains(s, "command =") {
		t.Errorf("codex http config must not spawn a command:\n%s", s)
	}
}

// TestInstallMCPHTTPDefaultAddr verifies an empty HTTP addr still yields a
// loopback remote URL at the server's default listen address.
func TestInstallMCPHTTPDefaultAddr(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	_, err := i.InstallMCP(MCPRequest{
		Agents:    []string{"opencode"},
		GolabBin:  "/bin/golab",
		Transport: "http",
		Mode:      "auto",
		DryRun:    boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	oc := nested(t, readMap(t, mcpPath(home, project, "opencode")), "mcp", "golab")
	if oc["type"] != "remote" || oc["url"] != "http://127.0.0.1:8080/mcp" {
		t.Fatalf("opencode http entry = %v", oc)
	}
}

// TestInstallMCPSpecificAgentsOnly writes only the requested agents.
func TestInstallMCPSpecificAgentsOnly(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	res, err := i.InstallMCP(MCPRequest{
		Agents:   []string{"cursor", "gemini"},
		GolabBin: "/bin/golab",
		Mode:     "auto",
		DryRun:   boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(res.Targets))
	}
	for _, agent := range []string{"cursor", "gemini"} {
		if _, err := os.Stat(mcpPath(home, project, agent)); err != nil {
			t.Errorf("%s missing: %v", agent, err)
		}
	}
	for _, agent := range []string{"opencode", "claude-code", "codex", "vscode"} {
		if _, err := os.Stat(mcpPath(home, project, agent)); !os.IsNotExist(err) {
			t.Errorf("%s should not exist: %v", agent, err)
		}
	}
}

// TestInstallMCPNoClobberAndIdempotent proves unrelated settings survive and
// repeating the call yields exactly one golab entry (no duplicate keys).
func TestInstallMCPNoClobberAndIdempotent(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	ccPath := mcpPath(home, project, "claude-code")
	if err := os.MkdirAll(filepath.Dir(ccPath), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := []byte(`{"mcpServers":{"other":{"command":"/keep"}},"theme":"dark"}`)
	if err := os.WriteFile(ccPath, initial, 0o640); err != nil {
		t.Fatal(err)
	}
	codexPath := mcpPath(home, project, "codex")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte("[workspace]\nroot = \"/keep\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	req := MCPRequest{Agents: []string{"claude-code", "codex"}, GolabBin: "/bin/golab", Mode: "auto", DryRun: boolPtr(false)}
	for n := 0; n < 2; n++ {
		if _, err := i.InstallMCP(req); err != nil {
			t.Fatalf("run %d: %v", n, err)
		}
	}
	m := readMap(t, ccPath)
	if m["theme"] != "dark" {
		t.Errorf("theme clobbered: %v", m["theme"])
	}
	servers := nested(t, m, "mcpServers")
	if _, ok := servers["other"]; !ok {
		t.Error("unrelated mcpServer clobbered")
	}
	if len(servers) != 2 {
		t.Errorf("duplicate/incorrect server count: %d (%v)", len(servers), servers)
	}

	toml, _ := os.ReadFile(codexPath)
	s := string(toml)
	if strings.Count(s, "[mcp_servers.golab]") != 1 {
		t.Errorf("duplicate codex section:\n%s", s)
	}
	if !strings.Contains(s, `root = "/keep"`) {
		t.Errorf("unrelated TOML clobbered:\n%s", s)
	}

	// A .bak of the first write exists and the original mode was preserved.
	if _, err := os.Stat(ccPath + ".bak"); err != nil {
		t.Errorf("no .bak: %v", err)
	}
	info, err := os.Stat(ccPath)
	if err != nil {
		t.Fatal(err)
	}
	// Windows does not honor/report os.Chmod permission bits (it reports 666).
	if runtime.GOOS != "windows" {
		if got := info.Mode().Perm(); got != 0o640 {
			t.Errorf("mode = %o, want 640", got)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(ccPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".agentinstall-tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestInstallMCPManualWritesNothingAndReturnsSnippets verifies manual mode is
// side-effect free and returns pasteable snippets.
func TestInstallMCPManualWritesNothingAndReturnsSnippets(t *testing.T) {
	i, home, project, syncCalls := newTestInstaller(t)
	res, err := i.InstallMCP(MCPRequest{
		Agents:   []string{"opencode", "claude-code", "codex"},
		GolabBin: "/bin/golab",
		Mode:     "manual",
		DryRun:   boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 3 {
		t.Fatalf("targets = %d", len(res.Targets))
	}
	for _, tr := range res.Targets {
		if tr.Outcome != "snippet" || tr.Snippet == "" {
			t.Errorf("%s outcome/snippet = %q/%q", tr.Target, tr.Outcome, tr.Snippet)
		}
		if !strings.Contains(tr.Snippet, "golab") {
			t.Errorf("%s snippet missing golab key: %q", tr.Target, tr.Snippet)
		}
	}
	if *syncCalls != 0 {
		t.Error("manual mode performed writes")
	}
	for _, agent := range AllAgentsList() {
		if _, err := os.Stat(mcpPath(home, project, string(agent))); !os.IsNotExist(err) {
			t.Errorf("%s file created in manual mode: %v", agent, err)
		}
	}
}

// TestInstallMCPDryRunWritesNothing verifies dry-run (the default) previews
// without touching disk.
func TestInstallMCPDryRunWritesNothing(t *testing.T) {
	i, home, project, syncCalls := newTestInstaller(t)
	res, err := i.InstallMCP(MCPRequest{Agents: []string{"all"}, GolabBin: "/bin/golab", Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun {
		t.Error("dry_run not reported true")
	}
	for _, tr := range res.Targets {
		if tr.Outcome != "would-write" {
			t.Errorf("%s outcome = %q", tr.Target, tr.Outcome)
		}
	}
	if *syncCalls != 0 {
		t.Error("dry run synced a directory")
	}
	for _, agent := range AllAgentsList() {
		if _, err := os.Stat(mcpPath(home, project, string(agent))); !os.IsNotExist(err) {
			t.Errorf("%s file created in dry run: %v", agent, err)
		}
	}
}

// TestInstallMCPRejectsTraversalAndUnknownAgents verifies the allowlist: no
// path-shaped or unknown target may be written.
func TestInstallMCPRejectsTraversalAndUnknownAgents(t *testing.T) {
	for _, agents := range [][]string{{"../../etc/passwd"}, {"/absolute/agent"}, {"opencode", "../evil"}} {
		i, home, project, _ := newTestInstaller(t)
		_, err := i.InstallMCP(MCPRequest{Agents: agents, GolabBin: "/bin/golab", DryRun: boolPtr(false)})
		if err == nil {
			t.Fatalf("agents %v accepted", agents)
		}
		for _, agent := range AllAgentsList() {
			if _, err := os.Stat(mcpPath(home, project, string(agent))); !os.IsNotExist(err) {
				t.Errorf("agents %v wrote %s", agents, agent)
			}
		}
	}
}

// TestInstallSkillsUnifiedAndSpecific verifies both known skill trees are
// copied into the unified dir and into explicitly named agent dirs, and that
// unrelated files are untouched.
func TestInstallSkillsUnifiedAndSpecific(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	unified := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(unified, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unified, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := i.InstallSkills(SkillsRequest{Targets: []string{"unified", "claude-code", "project"}, DryRun: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 3 {
		t.Fatalf("targets = %d", len(res.Targets))
	}
	for _, base := range []string{unified, filepath.Join(home, ".claude", "skills"), filepath.Join(project, ".agents", "skills")} {
		for _, skill := range SkillNamesList() {
			p := filepath.Join(base, skill, "SKILL.md")
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s missing: %v", p, err)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(unified, "keep.txt")); err != nil || string(b) != "keep" {
		t.Errorf("unrelated file clobbered: %q %v", b, err)
	}
}

// TestInstallSkillsAll verifies "all" covers unified plus every agent dir.
func TestInstallSkillsAll(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	res, err := i.InstallSkills(SkillsRequest{Targets: []string{"all"}, DryRun: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	bases := []string{
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".config", "opencode", "skills"),
		filepath.Join(home, ".gemini", "skills"),
		filepath.Join(home, ".cursor", "skills"),
		filepath.Join(project, ".agents", "skills"),
	}
	if len(res.Targets) != len(bases) {
		t.Fatalf("targets = %d, want %d", len(res.Targets), len(bases))
	}
	for _, base := range bases {
		if _, err := os.Stat(filepath.Join(base, "colab-mcp", "SKILL.md")); err != nil {
			t.Errorf("skills missing in %s: %v", base, err)
		}
	}
}

// TestInstallSkillsDryRunAndTraversal verifies dry-run writes nothing and an
// injected malicious/unknown skill tree is never copied.
func TestInstallSkillsDryRunAndTraversal(t *testing.T) {
	i, home, _, _ := newTestInstaller(t)
	res, err := i.InstallSkills(SkillsRequest{Targets: []string{"all"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun {
		t.Error("dry_run not reported")
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "colab-mcp")); !os.IsNotExist(err) {
		t.Errorf("dry run wrote skills: %v", err)
	}

	for _, targets := range [][]string{{"../../evil"}, {"/abs/target"}, {"colab-mcp"}} {
		i2, home2, _, _ := newTestInstaller(t)
		_, err := i2.InstallSkills(SkillsRequest{Targets: targets, DryRun: boolPtr(false)})
		if err == nil {
			t.Fatalf("targets %v accepted", targets)
		}
		if _, err := os.Stat(filepath.Join(home2, ".agents", "skills")); !os.IsNotExist(err) {
			t.Errorf("targets %v wrote files: %v", targets, err)
		}
	}

	// A fake FS with an allowlisted tree plus an arbitrary one: only the known
	// tree is copied.
	i3, home3, _, _ := newTestInstaller(t)
	i3.Skills = fstest.MapFS{
		"colab-mcp/SKILL.md": &fstest.MapFile{Data: []byte("skill")},
		"evil-skill/x.txt":   &fstest.MapFile{Data: []byte("evil")},
	}
	if _, err := i3.InstallSkills(SkillsRequest{Targets: []string{"unified"}, DryRun: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home3, ".agents", "skills")
	if _, err := os.Stat(filepath.Join(base, "colab-mcp", "SKILL.md")); err != nil {
		t.Errorf("allowed skill not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "evil-skill")); !os.IsNotExist(err) {
		t.Errorf("arbitrary skill copied: %v", err)
	}
}

// TestSkillNamesAreSorted keeps the reported/installed set deterministic.
func TestSkillNamesAreSorted(t *testing.T) {
	got := append([]string(nil), SkillNamesList()...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(SkillNamesList(), ",") {
		t.Fatalf("SkillNamesList() not sorted: %v", SkillNamesList())
	}
	if len(SkillNamesList()) != 2 {
		t.Fatalf("SkillNamesList() = %v, want exactly two portable skills", SkillNamesList())
	}
}

// TestPolicyAccessorsReturnCopies pins B-13: the agent/skill policy lists
// are unexported and AllAgentsList/SkillNamesList hand out copies, so a
// caller mutating its result can never corrupt the shared policy.
func TestPolicyAccessorsReturnCopies(t *testing.T) {
	agents := AllAgentsList()
	agents[0] = "mutated"
	if got := AllAgentsList(); len(got) != 6 || got[0] == "mutated" {
		t.Fatalf("mutating AllAgentsList() result leaked into later calls: %v", got)
	}
	skills := SkillNamesList()
	skills[0] = "mutated"
	if got := SkillNamesList(); len(got) != 2 || got[0] == "mutated" {
		t.Fatalf("mutating SkillNamesList() result leaked into later calls: %v", got)
	}
}

// TestEmbeddedSkillsMatchRepo guards against drift between the embedded copy
// and the portable skill shipped in .agents/skills. The file list is derived
// by walking both trees and comparing the two sets, so a file added to only
// one tree (or content drift in any file) fails here instead of shipping
// silently different skills via the release archive/Docker image (which read
// .agents/skills) versus the embedded copy.
func TestEmbeddedSkillsMatchRepo(t *testing.T) {
	repo := filepath.Join("..", "..", ".agents", "skills")

	embeddedFiles := map[string]bool{}
	err := fs.WalkDir(SkillsFS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		embeddedFiles[path] = true // fs paths are slash-separated by definition
		return nil
	})
	if err != nil {
		t.Fatalf("walking embedded skills: %v", err)
	}

	repoFiles := map[string]bool{}
	err = filepath.WalkDir(repo, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(repo, path)
		if err != nil {
			return err
		}
		repoFiles[filepath.ToSlash(rel)] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walking repo skills %s: %v", repo, err)
	}

	if len(repoFiles) == 0 || len(embeddedFiles) == 0 {
		t.Fatalf("skill trees must not be empty: repo=%d embedded=%d", len(repoFiles), len(embeddedFiles))
	}
	for rel := range repoFiles {
		if !embeddedFiles[rel] {
			t.Errorf("repo skill %s missing from embedded copy", rel)
		}
	}
	for rel := range embeddedFiles {
		if !repoFiles[rel] {
			t.Errorf("embedded skill %s missing from repo .agents/skills", rel)
		}
	}

	rels := make([]string, 0, len(repoFiles))
	for rel := range repoFiles {
		if embeddedFiles[rel] {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	for _, rel := range rels {
		want, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("repo skill %s: %v", rel, err)
		}
		got, err := fs.ReadFile(SkillsFS(), rel)
		if err != nil {
			t.Fatalf("embedded skill %s: %v", rel, err)
		}
		if string(want) != string(got) {
			t.Errorf("embedded skill %s drifted from repo", rel)
		}
	}
}

// TestInstallMCPCollapsesDuplicatePreexistingTOMLSections hardens the careful
// merge: a config that already contains two [mcp_servers.golab] sections must
// end up with exactly one after an idempotent write.
func TestInstallMCPCollapsesDuplicatePreexistingTOMLSections(t *testing.T) {
	i, home, _, _ := newTestInstaller(t)
	p := mcpPath(home, "", "codex")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := "[mcp_servers.golab]\ncommand = \"old\"\n\n[other]\nx = 1\n\n[mcp_servers.golab]\ncommand = \"older\"\n"
	if err := os.WriteFile(p, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := i.InstallMCP(MCPRequest{Agents: []string{"codex"}, GolabBin: "/bin/golab", DryRun: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(b), "[mcp_servers.golab]"); got != 1 {
		t.Errorf("sections = %d, want 1:\n%s", got, b)
	}
	if !strings.Contains(string(b), `x = 1`) {
		t.Errorf("unrelated section lost:\n%s", b)
	}
}

// TestMergeTOMLSectionCommentsAndSubtables verifies the line merge matches a
// header carrying a trailing comment, and drops orphaned subtables of the
// replaced section ([mcp_servers.golab.env] etc.) instead of leaving them
// behind to collide with the new body — while preserving unrelated sections
// and their subtables verbatim.
func TestMergeTOMLSectionCommentsAndSubtables(t *testing.T) {
	kv := []string{`command = "new"`, `args = ["--transport", "stdio"]`}

	t.Run("commented header and orphaned subtable", func(t *testing.T) {
		raw := "# top\n" +
			"[mcp_servers.golab] # mine\n" +
			"command = \"old\"\n\n" +
			"[mcp_servers.golab.env]\nSECRET = \"x\"\n\n" +
			"[other]\nx = 1\n\n[other.env]\nY = \"2\"\n"
		out := string(mergeTOMLSection([]byte(raw), "mcp_servers.golab", kv))
		if got := strings.Count(out, "[mcp_servers.golab]"); got != 1 {
			t.Errorf("parent sections = %d, want 1:\n%s", got, out)
		}
		for _, banned := range []string{`"old"`, `SECRET = "x"`, "[mcp_servers.golab.env]"} {
			if strings.Contains(out, banned) {
				t.Errorf("stale content %q survived:\n%s", banned, out)
			}
		}
		for _, want := range []string{`command = "new"`, "x = 1", "[other.env]", `Y = "2"`} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("subtable without parent", func(t *testing.T) {
		raw := "[mcp_servers.golab.env]\nFOO = \"bar\"\n\n[other]\nx = 1\n"
		out := string(mergeTOMLSection([]byte(raw), "mcp_servers.golab", kv))
		if strings.Contains(out, "FOO") || strings.Contains(out, "[mcp_servers.golab.env]") {
			t.Errorf("orphaned subtable survived:\n%s", out)
		}
		for _, want := range []string{"[mcp_servers.golab]", `command = "new"`, "x = 1"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q:\n%s", want, out)
			}
		}
	})
}

// TestSetNestedJSONToleratesJSONC verifies existing JSONC configs (line and
// block comments, trailing commas — common in opencode.jsonc and VS Code
// configs) merge instead of being rejected, comment-like text inside strings
// survives, and unrelated keys are preserved.
func TestSetNestedJSONToleratesJSONC(t *testing.T) {
	raw := []byte("{\n" +
		"  // a line comment\n" +
		"  \"theme\": \"dark\", /* inline */\n" +
		"  \"list\": [1, 2,],\n" +
		"  \"nested\": {\"url\": \"http://example.com//x\", \"s\": \"/*not a comment*/\",},\n" +
		"}\n")
	out, err := setNestedJSON(raw, []string{"mcp"}, "golab", map[string]any{"type": "local"})
	if err != nil {
		t.Fatalf("setNestedJSON(JSONC): %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("merged output is not strict JSON: %v (%s)", err, out)
	}
	if m["theme"] != "dark" {
		t.Errorf("unrelated key lost: %v", m)
	}
	list, _ := m["list"].([]any)
	if len(list) != 2 {
		t.Errorf("list = %v, want [1 2]", m["list"])
	}
	nst, _ := m["nested"].(map[string]any)
	if nst["url"] != "http://example.com//x" || nst["s"] != "/*not a comment*/" {
		t.Errorf("string contents mangled: %v", nst)
	}
	golab := nested(t, m, "mcp", "golab")
	if golab["type"] != "local" {
		t.Errorf("golab entry = %v", golab)
	}
}

// TestInstallMCPMergesExistingJSONCConfig proves the tolerance end-to-end: an
// opencode.json already containing JSONC comments and a trailing comma gains
// the golab entry under mcp and keeps its unrelated keys.
func TestInstallMCPMergesExistingJSONCConfig(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	p := mcpPath(home, project, "opencode")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := "{\n  // user tweaks\n  \"theme\": \"dark\",\n}\n"
	if err := os.WriteFile(p, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := i.InstallMCP(MCPRequest{Agents: []string{"opencode"}, GolabBin: "/bin/golab", DryRun: boolPtr(false)}); err != nil {
		t.Fatalf("InstallMCP over JSONC: %v", err)
	}
	m := readMap(t, p)
	if m["theme"] != "dark" {
		t.Errorf("theme clobbered: %v", m)
	}
	if e := nested(t, m, "mcp", "golab"); e["type"] != "local" {
		t.Errorf("golab entry = %v", e)
	}
}

// TestInstallMCPHTTPDoesNotRequireBin proves an HTTP-only (remote URL) install
// needs no binary path: the entry carries only the derived loopback URL, in
// both auto-write and manual-snippet modes.
func TestInstallMCPHTTPDoesNotRequireBin(t *testing.T) {
	i, home, project, _ := newTestInstaller(t)
	res, err := i.InstallMCP(MCPRequest{
		Agents:    []string{"all"},
		Transport: "http",
		Addr:      "127.0.0.1:9091",
		Mode:      "auto",
		DryRun:    boolPtr(false),
	})
	if err != nil {
		t.Fatalf("http install without bin: %v", err)
	}
	if len(res.Targets) != len(AllAgentsList()) {
		t.Fatalf("targets = %d, want %d", len(res.Targets), len(AllAgentsList()))
	}
	oc := nested(t, readMap(t, mcpPath(home, project, "opencode")), "mcp", "golab")
	if oc["type"] != "remote" || oc["url"] != "http://127.0.0.1:9091/mcp" {
		t.Fatalf("opencode http entry = %v", oc)
	}
	if _, has := oc["command"]; has {
		t.Fatalf("http entry must not spawn a command: %v", oc)
	}

	// Manual (snippet) mode must also work without a binary path.
	res, err = i.InstallMCP(MCPRequest{
		Agents:    []string{"claude-code"},
		Transport: "http",
		Mode:      "manual",
		DryRun:    boolPtr(false),
	})
	if err != nil {
		t.Fatalf("http manual without bin: %v", err)
	}
	if len(res.Targets) != 1 || res.Targets[0].Outcome != "snippet" ||
		!strings.Contains(res.Targets[0].Snippet, "http://127.0.0.1:8080/mcp") {
		t.Fatalf("http manual targets = %+v", res.Targets)
	}
}

// TestInstallMCPStdioRequiresBin proves the binary requirement stays for
// stdio writes (the default transport), in auto and dry-run modes alike, and
// that a missing binary writes nothing.
func TestInstallMCPStdioRequiresBin(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport string
		dryRun    *bool
	}{
		{"default transport write", "", boolPtr(false)},
		{"explicit stdio write", "stdio", boolPtr(false)},
		{"stdio dry run", "stdio", nil},
		{"stdio manual", "stdio", boolPtr(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i, home, project, _ := newTestInstaller(t)
			mode := "auto"
			if strings.Contains(tc.name, "manual") {
				mode = "manual"
			}
			_, err := i.InstallMCP(MCPRequest{
				Agents:    []string{"opencode"},
				Transport: tc.transport,
				Mode:      mode,
				DryRun:    tc.dryRun,
			})
			if err == nil || !strings.Contains(err.Error(), "golab_bin is required") {
				t.Fatalf("stdio without bin: err = %v, want golab_bin required", err)
			}
			if _, statErr := os.Stat(mcpPath(home, project, "opencode")); !os.IsNotExist(statErr) {
				t.Fatalf("missing-bin install wrote a config: %v", statErr)
			}
		})
	}
}
