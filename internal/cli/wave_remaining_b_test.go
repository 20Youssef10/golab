package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/detach"
	"github.com/20Youssef10/golab/internal/state"
)

// B9: sessions --json is a native JSON document with created_at, local
// flag, and ExpireTime-derived remaining lifetime only when the Public
// API model exposed it.
func TestSessionsJSONWithCreatedAtAndExpiry(t *testing.T) {
	rt := webAttachRuntime()
	rt.ExpireTime = time.Now().UTC().Add(2 * time.Hour)
	h := newPublicAttachHarness(t, rt)
	// Attach locally with a fixed created_at.
	s := h.putSession(t, "web1")
	s.Endpoint, s.RuntimeName = rt.Endpoint, rt.Name
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.CreatedAt = &created
	if err := h.deps.Store.Put(s); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "sessions", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	var doc struct {
		Schema   string `json:"schema"`
		Count    int    `json:"count"`
		Sessions []struct {
			Name             string `json:"name"`
			Endpoint         string `json:"endpoint"`
			Local            bool   `json:"local"`
			CreatedAt        string `json:"created_at"`
			ExpireTime       string `json:"expire_time"`
			ExpiresInSeconds int64  `json:"expires_in_seconds"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("sessions --json not a document: %v %q", err, h.stdout.String())
	}
	if doc.Count != 1 || len(doc.Sessions) != 1 {
		t.Fatalf("doc = %+v", doc)
	}
	got := doc.Sessions[0]
	if got.Name != "web1" || !got.Local || got.CreatedAt != created.Format(time.RFC3339) {
		t.Fatalf("session = %+v", got)
	}
	if got.ExpireTime == "" || got.ExpiresInSeconds < 3600 || got.ExpiresInSeconds > 7200 {
		t.Fatalf("expiry not exposed/guarded: %+v", got)
	}
	if strings.Contains(h.stdout.String(), attachTestToken) {
		t.Fatal("token leaked into sessions --json")
	}
}

// B9: under --output json the --json document stays native (pass-through),
// never JSON-in-string events.
func TestSessionsJSONUnderOutputJSONIsNative(t *testing.T) {
	rt := webAttachRuntime()
	h := newPublicAttachHarness(t, rt)
	s := h.putSession(t, "web1")
	s.Endpoint, s.RuntimeName = rt.Endpoint, rt.Name
	if err := h.deps.Store.Put(s); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "--output", "json", "sessions", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	var doc struct {
		Count    int             `json:"count"`
		Sessions json.RawMessage `json:"sessions"`
		Events   json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("not native doc: %v %q", err, h.stdout.String())
	}
	if doc.Count != 1 || len(doc.Events) != 0 {
		t.Fatalf("doc = %+v raw=%q", doc, h.stdout.String())
	}
}

// B9: text sessions line carries remaining lifetime when ExpireTime was
// exposed, and omits it when absent (tunnel plane: no ExpireTime model).
func TestSessionsTextShowsExpiryWhenExposed(t *testing.T) {
	rt := webAttachRuntime()
	h := newPublicAttachHarness(t, rt)
	if code := h.run(t, "", "sessions", "--web"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "Expires in:") {
		t.Fatalf("expiry missing from text line: %q", h.stdout.String())
	}
}

// B9: status --json document + watch/json combination rejected.
func TestStatusJSON(t *testing.T) {
	h := newHarness(t)
	h.assignAndStore(t, "s1", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	if code := h.run(t, "", "status", "-s", "s1", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	var doc struct {
		Count    int `json:"count"`
		Sessions []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("status --json: %v %q", err, h.stdout.String())
	}
	if doc.Count != 1 || doc.Sessions[0].Name != "s1" || doc.Sessions[0].Status == "" {
		t.Fatalf("doc=%+v", doc)
	}
	if code := h.run(t, "", "status", "--json", "--watch"); code == 0 {
		t.Fatal("status --json --watch accepted")
	}
}

// B9: jobs --json document.
func TestJobsJSON(t *testing.T) {
	h := newHarness(t)
	fc := newFakeContents(t)
	h.putSession(t, "s1")
	h.attachContents(t, fc)
	writeManifest(t, h, detach.Record{
		ID: "run-abc123", Session: "s1", Script: "job.py",
		StartedAt: time.Now().UTC().Add(-2 * time.Minute), TTL: "1h",
	})
	base := "content/.golab/runs/run-abc123"
	fc.addFile(base+"/meta.json", `{"id":"run-abc123","session":"s1","script":"job.py","ttl":"1h"}`)
	fc.addFile(base+"/exit", "0")
	if code := h.run(t, "", "jobs", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	var doc struct {
		Count int `json:"count"`
		Jobs  []struct {
			ID              string `json:"id"`
			Session         string `json:"session"`
			Status          string `json:"status"`
			ExitCode        string `json:"exit_code"`
			DurationSeconds int64  `json:"duration_seconds"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("jobs --json: %v %q", err, h.stdout.String())
	}
	if doc.Count != 1 || doc.Jobs[0].ID != "run-abc123" || doc.Jobs[0].Status != "exited" || doc.Jobs[0].ExitCode != "0" {
		t.Fatalf("doc=%+v", doc)
	}
}

// B9: created_at persists on new sessions and legacy JSON without it loads.
func TestSessionCreatedAtPersistedAndLegacyLoads(t *testing.T) {
	h := newHarness(t)
	h.assignAndStore(t, "s1", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	s, err := h.deps.Store.Get("s1")
	if err != nil {
		t.Fatal(err)
	}
	// assignAndStore builds the Session itself; createSession is the
	// production path exercised via `new` below.
	_ = s
	if code := h.run(t, "", "new", "-s", "fresh1"); code != 0 {
		t.Fatalf("new exit=%d stderr=%q", code, h.stderr.String())
	}
	fresh, err := h.deps.Store.Get("fresh1")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.CreatedAt == nil || fresh.CreatedAt.IsZero() {
		t.Fatalf("created_at not persisted: %+v", fresh)
	}
	// Legacy: a record without created_at still decodes.
	legacy := state.Session{Name: "legacy1", Endpoint: "e1"}
	if err := h.deps.Store.Put(legacy); err != nil {
		t.Fatal(err)
	}
	got, err := h.deps.Store.Get("legacy1")
	if err != nil || got.CreatedAt != nil {
		t.Fatalf("legacy load: %+v err=%v", got, err)
	}
}
