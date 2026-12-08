package internal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// bigJSON is an integer above 2^53: float64 cannot represent it exactly
// (it rounds to 9007199254740992), so it is the regression witness for
// arbitrary-precision sys:JSON reads.
const bigJSON = "9007199254740993"

func bigDocPayload(big string) string {
	return fmt.Sprintf(`[{"@type":"Artifact","@id":"Artifact/big","locator":"big",`+
		`"properties":{"big":%s,"nested":{"bigger":9007199254740995},"arr":[%s]}}]`, big, big)
}

// TestClientDocumentReadsUseNumber pins the read-side fidelity contract:
// every document read decodes with UseNumber, so a sys:JSON integer above
// 2^53 survives as its exact json.Number literal.
func TestClientDocumentReadsUseNumber(t *testing.T) {
	payload := bigDocPayload(bigJSON)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, payload)
	}))
	defer ts.Close()
	c := NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})

	check := func(label string, doc map[string]any, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		props, ok := doc["properties"].(map[string]any)
		if !ok {
			t.Fatalf("%s: properties = %T", label, doc["properties"])
		}
		if props["big"] != json.Number(bigJSON) {
			t.Fatalf("%s: big = %#v (%T), want json.Number(%s)", label, props["big"], props["big"], bigJSON)
		}
		nested := props["nested"].(map[string]any)
		if nested["bigger"] != json.Number("9007199254740995") {
			t.Fatalf("%s: nested big = %#v (%T)", label, nested["bigger"], nested["bigger"])
		}
		arr := props["arr"].([]any)
		if arr[0] != json.Number(bigJSON) {
			t.Fatalf("%s: array big = %#v (%T)", label, arr[0], arr[0])
		}
	}

	doc, found, err := c.GetOne("Artifact/big")
	if !found {
		t.Fatal("GetOne: not found")
	}
	check("GetOne", doc, err)

	doc, found, err = c.GetOneAt("Artifact/big", "")
	if !found {
		t.Fatal("GetOneAt: not found")
	}
	check("GetOneAt", doc, err)

	docs, err := c.List("Artifact")
	if len(docs) != 1 {
		t.Fatalf("List: %d docs", len(docs))
	}
	check("List", docs[0], err)

	docs, err = c.ListAt("Artifact", "")
	if len(docs) != 1 {
		t.Fatalf("ListAt: %d docs", len(docs))
	}
	check("ListAt", docs[0], err)

	docs, err = c.ListAllDocs()
	if len(docs) != 1 {
		t.Fatalf("ListAllDocs: %d docs", len(docs))
	}
	check("ListAllDocs", docs[0], err)
}

// TestDocEndpointPreservesLargeInteger pins the /doc passthrough: the
// handler must emit the exact stored integer, not a float64 rendering.
func TestDocEndpointPreservesLargeInteger(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, bigDocPayload(bigJSON))
	}))
	defer backend.Close()
	c := NewClient(Config{URL: backend.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"})
	mux := BuildMux(c, "")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/doc?id=Artifact/big", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /doc = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), bigJSON) {
		t.Fatalf("/doc rounded the integer: %s", rec.Body.String())
	}
	var doc map[string]any
	if err := readJSON(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	props := doc["properties"].(map[string]any)
	if props["big"] != json.Number(bigJSON) {
		t.Fatalf("/doc big = %#v (%T), want %s", props["big"], props["big"], bigJSON)
	}
}

// TestDumpDiffDetectsPrecisionLoss pins the compact verification gate:
// source/target documents that differ only in a >2^53 integer must be
// reported as different, never compared equal through float64.
func TestDumpDiffDetectsPrecisionLoss(t *testing.T) {
	newClient := func(payload string) (*Client, func()) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, payload)
		}))
		return NewClient(Config{URL: ts.URL, User: "admin", Key: "root", Account: "admin", DB: "db1"}), ts.Close
	}

	a, closeA := newClient(bigDocPayload(bigJSON))
	defer closeA()
	b, closeB := newClient(bigDocPayload("9007199254740992"))
	defer closeB()
	diffs, err := DumpDiff(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || !strings.Contains(diffs[0], "Artifact/big") {
		t.Fatalf("precision-only difference must be reported, got %v", diffs)
	}

	same, closeSame := newClient(bigDocPayload(bigJSON))
	defer closeSame()
	diffs, err = DumpDiff(a, same)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 0 {
		t.Fatalf("identical exact integers must compare equal, got %v", diffs)
	}
}

// TestCopyDocPreservesJSONNumbers pins the compact replay copy path: a
// marshal/unmarshal deep copy must not round sys:JSON numbers.
func TestCopyDocPreservesJSONNumbers(t *testing.T) {
	in := map[string]any{
		"@type": "Artifact",
		"@id":   "Artifact/big",
		"properties": map[string]any{
			"big": json.Number(bigJSON),
			"arr": []any{json.Number("9007199254740995")},
		},
	}
	out, err := copyDoc(in)
	if err != nil {
		t.Fatal(err)
	}
	props := out["properties"].(map[string]any)
	if props["big"] != json.Number(bigJSON) {
		t.Fatalf("copyDoc big = %#v (%T)", props["big"], props["big"])
	}
	if props["arr"].([]any)[0] != json.Number("9007199254740995") {
		t.Fatalf("copyDoc array = %#v", props["arr"])
	}
}
