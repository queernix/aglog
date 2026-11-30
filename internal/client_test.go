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
	c.cfg.DB = fmt.Sprintf("aglog_test_%d", time.Now().UnixNano()%1000)
	_ = c.DeleteDB() // ignore: may not exist
	t.Cleanup(func() { _ = c.DeleteDB() })
	return c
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
