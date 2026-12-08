package internal

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdoutErr runs fn with os.Stdout redirected to a pipe and returns the
// captured text plus fn's error. CLI tests use it to pin the printed id.
func captureStdoutErr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	ferr := fn()
	_ = w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	_ = r.Close()
	return string(b), ferr
}

func TestArtifactAddUpsertAliasAndProperties(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog artifact add", "upsert + alias + properties"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGLOG_DB", c.cfg.DB)

	dir := t.TempDir()
	propsPath := filepath.Join(dir, "props.json")
	if err := os.WriteFile(propsPath, []byte(`{"@context":"x","normal":1,"nested":{"a":[1,2]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	locator := "arn:aws:ec2:us-east-1:123456789012:instance/i-0abc"
	wantID := ArtifactID(locator)

	// --path is the alias for --locator; the command prints the id.
	out, err := captureStdoutErr(t, func() error {
		return CmdArtifactAdd([]string{"--kind", "aws:ec2:instance", "--path", locator,
			"--label", "web", "--properties", propsPath})
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != wantID {
		t.Fatalf("artifact add must print the locator-derived id %s, got %q", wantID, out)
	}
	doc, found, err := c.GetOne(wantID)
	if err != nil || !found {
		t.Fatalf("artifact missing: found=%v err=%v", found, err)
	}
	if str(doc, "locator") != locator || str(doc, "kind") != "aws:ec2:instance" || str(doc, "label") != "web" {
		t.Fatalf("artifact add wrote the wrong envelope: %v", doc)
	}
	props, ok := doc["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties did not round-trip as JSON: %T %v", doc["properties"], doc["properties"])
	}
	if props["@context"] != "x" || props["normal"] != json.Number("1") {
		t.Fatalf("properties lost @-key or number fidelity: %v", props)
	}
	if nested, ok := props["nested"].(map[string]any); !ok || len(nested["a"].([]any)) != 2 {
		t.Fatalf("properties lost nested JSON: %v", props)
	}

	// Upsert by locator: same id, updated label, unspecified properties
	// preserved (no second Artifact, no synthetic Activity).
	out, err = captureStdoutErr(t, func() error {
		return CmdArtifactAdd([]string{"--kind", "aws:ec2:instance", "--locator", locator, "--label", "web-2"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != wantID {
		t.Fatalf("upsert must keep the locator-derived id: %q", out)
	}
	doc, _, _ = c.GetOne(wantID)
	if str(doc, "label") != "web-2" {
		t.Fatalf("upsert did not update the label: %v", doc)
	}
	if _, ok := doc["properties"].(map[string]any); !ok {
		t.Fatalf("upsert without --properties must preserve stored properties: %v", doc)
	}
	artifacts, err := c.List("Artifact")
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("upsert must keep exactly one Artifact, got %d", len(artifacts))
	}
	activities, err := c.List("Activity")
	if err != nil {
		t.Fatal(err)
	}
	if len(activities) != 0 {
		t.Fatalf("artifact add must not invent synthetic activities: %v", activities)
	}
}

func TestArtifactAddLargeIntegerFidelity(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog artifact big ints", "arbitrary-precision sys:JSON"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGLOG_DB", c.cfg.DB)

	propsPath := filepath.Join(t.TempDir(), "big-props.json")
	if err := os.WriteFile(propsPath, []byte(
		`{"big":9007199254740993,"nested":{"bigger":9007199254740995},"arr":[9007199254740997]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	locator := "arn:aws:ec2:us-east-1:123456789012:instance/i-big"

	// artifact add must store the exact integer lexemes.
	out, err := captureStdoutErr(t, func() error {
		return CmdArtifactAdd([]string{"--kind", "aws:ec2:instance", "--locator", locator,
			"--label", "big-1", "--properties", propsPath})
	})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(out)
	assertBigProps := func(label string, doc map[string]any) {
		t.Helper()
		props, ok := doc["properties"].(map[string]any)
		if !ok {
			t.Fatalf("%s: properties = %T %v", label, doc["properties"], doc["properties"])
		}
		if props["big"] != json.Number("9007199254740993") {
			t.Fatalf("%s: big = %#v (%T), want exact 9007199254740993", label, props["big"], props["big"])
		}
		nested := props["nested"].(map[string]any)
		if nested["bigger"] != json.Number("9007199254740995") {
			t.Fatalf("%s: nested big = %#v (%T)", label, nested["bigger"], nested["bigger"])
		}
		if props["arr"].([]any)[0] != json.Number("9007199254740997") {
			t.Fatalf("%s: array big = %#v", label, props["arr"])
		}
	}
	doc, found, err := c.GetOne(id)
	if err != nil || !found {
		t.Fatalf("artifact missing: found=%v err=%v", found, err)
	}
	assertBigProps("after add", doc)

	// A label-only upsert reads the stored document and writes it back;
	// the properties must survive with every digit intact.
	if _, err := captureStdoutErr(t, func() error {
		return CmdArtifactAdd([]string{"--kind", "aws:ec2:instance", "--locator", locator, "--label", "big-2"})
	}); err != nil {
		t.Fatal(err)
	}
	doc, _, _ = c.GetOne(id)
	if str(doc, "label") != "big-2" {
		t.Fatalf("label-only upsert did not update label: %v", doc)
	}
	assertBigProps("after label-only upsert", doc)
}

func TestArtifactAddPropertiesStdinAndInvalid(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog artifact properties", "stdin + invalid"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGLOG_DB", c.cfg.DB)

	// stdin (`-`) payload.
	oldStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`{"@context":"stdin","n":7}`)); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	os.Stdin = r
	id, err := artifactAdd(c, "arn:aws:iam::123:role/app", "aws:iam:role", "", "-", "tester")
	os.Stdin = oldStdin
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	doc, found, err := c.GetOne(id)
	if err != nil || !found {
		t.Fatalf("stdin artifact missing: found=%v err=%v", found, err)
	}
	props, ok := doc["properties"].(map[string]any)
	if !ok || props["@context"] != "stdin" || props["n"] != json.Number("7") {
		t.Fatalf("stdin properties did not round-trip: %v", doc["properties"])
	}

	// Invalid JSON fails before any write.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"unterminated"`), 0o600); err != nil {
		t.Fatal(err)
	}
	badLocator := "arn:aws:iam::123:role/bad"
	if _, err := artifactAdd(c, badLocator, "aws:iam:role", "", bad, "tester"); err == nil {
		t.Fatal("invalid --properties JSON must fail")
	}
	if _, found, err := c.GetOne(ArtifactID(badLocator)); err != nil || found {
		t.Fatalf("invalid properties must leave no artifact: found=%v err=%v", found, err)
	}

	// Alias resolution: same value is fine; conflicting values are a usage error.
	if got, err := resolveLocatorAlias("", "x"); err != nil || got != "x" {
		t.Fatalf("resolveLocatorAlias empty/--path = %q, %v", got, err)
	}
	if got, err := resolveLocatorAlias("x", "x"); err != nil || got != "x" {
		t.Fatalf("resolveLocatorAlias same = %q, %v", got, err)
	}
	if _, err := resolveLocatorAlias("x", "y"); err == nil {
		t.Fatal("conflicting --locator/--path must fail")
	}
}

// TestArtifactPropertiesWoqlDotRoundTrip pins the native sys:JSON query
// path: ReadDocument the containing Artifact, dot `properties`, then dot
// fields — including a JSON-LD-control-looking `@context` key.
func TestArtifactPropertiesWoqlDotRoundTrip(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog sysjson dot", "sys:JSON dot round-trip"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	propsPath := filepath.Join(t.TempDir(), "props.json")
	if err := os.WriteFile(propsPath, []byte(`{"@context":"x","normal":1,"nested":{"a":[1,2]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := artifactAdd(c, "arn:aws:ec2:us-east-1:123:instance/i-dot", "aws:ec2:instance", "", propsPath, "tester")
	if err != nil {
		t.Fatal(err)
	}
	q := woqlAnd(
		map[string]any{"@type": "ReadDocument", "identifier": woqlNodeConst(id), "document": woqlValueVar("Doc")},
		map[string]any{"@type": "Dot", "document": woqlDataVar("Doc"),
			"field": woqlLiteral("properties"), "value": woqlDataVar("Props")},
		map[string]any{"@type": "Dot", "document": woqlDataVar("Props"),
			"field": woqlLiteral("normal"), "value": woqlDataVar("N")},
		map[string]any{"@type": "Dot", "document": woqlDataVar("Props"),
			"field": woqlLiteral("@context"), "value": woqlDataVar("C")},
	)
	bindings, err := c.Woql(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 {
		t.Fatalf("dot query must return one binding row, got %d: %v", len(bindings), bindings)
	}
	if bindings[0]["N"] != json.Number("1") {
		t.Fatalf("dot normal = %v, want 1", bindings[0]["N"])
	}
	if bindings[0]["C"] != "x" {
		t.Fatalf("dot @context = %v, want x (JSON-LD-control key must be addressable)", bindings[0]["C"])
	}
}
