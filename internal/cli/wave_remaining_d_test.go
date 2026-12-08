package cli

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/state"
)

// D14: status --all-accounts is a read-only local summary across profiles.
func TestStatusAllAccounts(t *testing.T) {
	h := newHarness(t)
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice", Email: "alice@example.com"}); err != nil {
		t.Fatal(err)
	}
	// Default profile has the harness store's sessions via h.dir/sessions.json;
	// give alice her own store file.
	aliceStore, err := state.NewStore(filepath.Join(h.dir, account.SessionsFileName("alice")))
	if err != nil {
		t.Fatal(err)
	}
	if err := aliceStore.Put(state.Session{Name: "vm-alice", Endpoint: "ep-a"}); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.Store.Put(state.Session{Name: "vm-default", Endpoint: "ep-d"}); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "status", "--all-accounts"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	out := h.stdout.String()
	for _, want := range []string{"default", "vm-default", "alice", "vm-alice"} {
		if !strings.Contains(out, want) {
			t.Errorf("all-accounts output lacks %q: %q", want, out)
		}
	}
	// JSON shape.
	if code := h.run(t, "", "status", "--all-accounts", "--json"); code != 0 {
		t.Fatalf("json exit=%d stderr=%q", code, h.stderr.String())
	}
	var doc struct {
		Count    int `json:"count"`
		Accounts []struct {
			Name         string   `json:"name"`
			Active       bool     `json:"active"`
			SessionCount int      `json:"session_count"`
			Sessions     []string `json:"sessions"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("all-accounts --json: %v %q", err, h.stdout.String())
	}
	if doc.Count != 2 {
		t.Fatalf("doc=%+v", doc)
	}
	// Conflicting flags are usage errors.
	if code := h.run(t, "", "status", "--all-accounts", "-s", "vm-default"); code == 0 {
		t.Error("--all-accounts with -s accepted")
	}
	if code := h.run(t, "", "status", "--all-accounts", "--watch"); code == 0 {
		t.Error("--all-accounts with --watch accepted")
	}
}

// D14: account add best-effort fills Profile.Email from tokeninfo after
// sign-in; a lookup failure never fails the add.
func TestAccountAddBestEffortEmailFromTokeninfo(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
	r := testAccountRegistry(t, h)

	oldLookup := accountLookupEmail
	t.Cleanup(func() { accountLookupEmail = oldLookup })
	accountLookupEmail = func(_ context.Context, _ *app.Deps, name string) (string, error) {
		if name != "carol" {
			t.Errorf("lookup for %q", name)
		}
		return "carol@example.com", nil
	}
	if code := h.run(t, "", "account", "add", "carol"); code != 0 {
		t.Fatalf("add exit=%d stderr=%q", code, h.stderr.String())
	}
	p, err := r.Get("carol")
	if err != nil || p.Email != "carol@example.com" {
		t.Fatalf("carol profile=%+v err=%v, want tokeninfo email", p, err)
	}

	accountLookupEmail = func(_ context.Context, _ *app.Deps, _ string) (string, error) {
		return "", errors.New("tokeninfo unavailable")
	}
	if code := h.run(t, "", "account", "add", "dave"); code != 0 {
		t.Fatalf("add with lookup failure exit=%d stderr=%q, want success", code, h.stderr.String())
	}
	p, err = r.Get("dave")
	if err != nil || p.Email != "" {
		t.Fatalf("dave profile=%+v err=%v", p, err)
	}
}
