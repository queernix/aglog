package internal

import (
	"fmt"
	"testing"
	"time"
)

// testClient returns a client pointed at a throwaway test database.
// Skips when the local TerminusDB is not running.
func testClient(t *testing.T) *Client {
	t.Helper()
	c := NewClient(LoadConfig())
	if !c.Ping() {
		t.Skipf("TerminusDB not reachable at %s — start it: docker compose up -d", c.cfg.URL)
	}
	c.cfg.DB = fmt.Sprintf("aglog_test_%d", timeNowNanos())
	_ = c.DeleteDB() // ignore: may not exist
	t.Cleanup(func() { _ = c.DeleteDB() })
	return c
}

// timeNowNanos is collision-proof: the full UnixNano value makes two
// concurrent/sequential test clients sharing a DB name effectively
// impossible (the old UnixNano%1000 collided ~1 in 1000 runs).
func timeNowNanos() int64 { return time.Now().UnixNano() }

// TestTestClientsGetDistinctDBs pins the helper's collision-proof contract.
// (The old %1000 suffix made the underlying flake a 1-in-1000 event, so a
// failing RED was not reproducible — this test pins the fixed behavior.)
func TestTestClientsGetDistinctDBs(t *testing.T) {
	c1 := testClient(t)
	c2 := testClient(t)
	if c1.cfg.DB == c2.cfg.DB {
		t.Fatalf("two test clients collided on DB name %q", c1.cfg.DB)
	}
}

func TestClientDBLifecycle(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	ok, err := c.DBExists()
	if err != nil || !ok {
		t.Fatalf("DBExists=%v err=%v", ok, err)
	}
	if err := c.CreateDB("again", "idempotent"); err != nil {
		t.Fatalf("second CreateDB must be a no-op: %v", err)
	}
	if err := c.DeleteDB(); err != nil {
		t.Fatal(err)
	}
	ok, _ = c.DBExists()
	if ok {
		t.Fatal("db should be gone")
	}
}

func TestClientDocuments(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	// idempotent re-apply
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatalf("schema re-apply failed: %v", err)
	}
	classes, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	// The schema graph always contains one @context doc; count Class docs.
	n := 0
	for _, d := range classes {
		if typeOf(d) == "Class" {
			n++
		}
	}
	if n != len(SchemaDocs()) {
		t.Fatalf("expected %d schema classes, got %d", len(SchemaDocs()), n)
	}

	// insert (supplied id) + list + getone
	ids, err := c.Post([]map[string]any{{"@type": "Agent", "@id": "Agent/hermes", "name": "hermes"}}, "tester", "unit insert", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "Agent/hermes" {
		t.Fatalf("unexpected ids: %v", ids)
	}
	docs, err := c.List("Agent")
	if err != nil || len(docs) != 1 || str(docs[0], "name") != "hermes" {
		t.Fatalf("list: %v %v", docs, err)
	}
	doc, found, err := c.GetOne("Agent/hermes")
	if err != nil || !found || str(doc, "name") != "hermes" {
		t.Fatalf("getone: %v %v %v", doc, found, err)
	}
	if _, found, _ := c.GetOne("Agent/missing"); found {
		t.Fatal("missing doc reported found")
	}

	// replace
	doc["description"] = "the local agent"
	if err := c.Replace(doc, "tester", "unit replace"); err != nil {
		t.Fatal(err)
	}
	doc2, _, _ := c.GetOne("Agent/hermes")
	if str(doc2, "description") != "the local agent" {
		t.Fatalf("replace did not stick: %v", doc2)
	}
}
