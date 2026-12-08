package internal

import (
	"testing"
)

// schema007As006 renders the canonical head schema back to its 006 shape:
// the legacy Artifact.path (007 renames it) and no migration-007 properties.
// It is the realistic starting point for migration-007 tests without
// replaying the whole migration history.
func schema007As006(t *testing.T) []map[string]any {
	t.Helper()
	docs := SchemaDocs()
	for _, d := range docs {
		switch idOf(d) {
		case "Artifact":
			delete(d, "locator")
			delete(d, "label")
			delete(d, "properties")
			delete(d, "references")
			delete(d, "part_of")
			d["path"] = "xsd:string"
		case "Activity", "Knowledge":
			delete(d, "references")
		}
	}
	return docs
}

func TestSchemaArtifactFlexibleDocs(t *testing.T) {
	var artifact, activity, knowledge map[string]any
	for _, d := range SchemaDocs() {
		switch idOf(d) {
		case "Artifact":
			artifact = d
		case "Activity":
			activity = d
		case "Knowledge":
			knowledge = d
		}
	}
	if artifact == nil || activity == nil || knowledge == nil {
		t.Fatal("Artifact/Activity/Knowledge class missing from SchemaDocs")
	}
	if _, legacy := artifact["path"]; legacy {
		t.Fatal("head schema must not carry the legacy Artifact.path")
	}
	if artifact["locator"] != "xsd:string" {
		t.Fatalf("Artifact.locator must be required xsd:string: %v", artifact["locator"])
	}
	if !isOptional(artifact["label"], "xsd:string") {
		t.Fatalf("Artifact.label must be Optional xsd:string: %v", artifact["label"])
	}
	if !isOptional(artifact["properties"], "sys:JSON") {
		t.Fatalf("Artifact.properties must be Optional sys:JSON: %v", artifact["properties"])
	}
	if !isSet(artifact["references"], "Artifact") {
		t.Fatalf("Artifact.references must be Set<Artifact>: %v", artifact["references"])
	}
	if !isOptional(artifact["part_of"], "Artifact") {
		t.Fatalf("Artifact.part_of must be Optional<Artifact>: %v", artifact["part_of"])
	}
	if !isSet(activity["references"], "Artifact") {
		t.Fatalf("Activity.references must be Set<Artifact>: %v", activity["references"])
	}
	if !isSet(knowledge["references"], "Artifact") {
		t.Fatalf("Knowledge.references must be Set<Artifact>: %v", knowledge["references"])
	}
	// The flexible envelope stays identifier-shaped: UNEMBEDDED (the
	// thin-type rule, TestSchemaEmbeddingCoverage).
	if _, ok := artifact["@metadata"]; ok {
		t.Fatalf("Artifact must stay unembedded: %v", artifact["@metadata"])
	}
}

// TestMigration007FlexibleArtifact is the live migration gate:
// dry-run → apply → data preserved → idempotent re-apply → migrated schema
// identical to a fresh ApplySchema(SchemaDocs()).
func TestMigration007FlexibleArtifact(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog migration 007", "flexible artifact"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(schema007As006(t)); err != nil {
		t.Fatal(err)
	}
	// A legacy artifact with a value only in `path` — the MoveClassProperty
	// must carry the instance data to `locator`.
	if _, err := c.Post([]map[string]any{{
		"@type": "Artifact", "@id": "Artifact/legacy", "path": "s3://bucket/x",
		"kind": "data", "at": "2026-12-08T00:00:00Z",
	}}, "tester", "seed legacy artifact", false); err != nil {
		t.Fatal(err)
	}

	m, ok := migrationByID("007")
	if !ok {
		t.Fatal("migrationByID(007) not found")
	}
	dry, err := m.DryRun(c)
	if err != nil {
		t.Fatal(err)
	}
	if dry.InstanceOperations != 1 {
		t.Fatalf("MoveClassProperty must report the legacy artifact as one instance operation, got %d", dry.InstanceOperations)
	}
	if dry.SchemaOperations != 7 {
		t.Fatalf("schema_operations = %d, want 7 (move + 6 property additions)", dry.SchemaOperations)
	}
	if !schemaDocsEqual(dry.PostSchema, SchemaDocs()) {
		t.Fatalf("dry-run post-schema != SchemaDocs:\n%s\nwant:\n%s",
			canonicalDocs(dry.PostSchema), canonicalDocs(SchemaDocs()))
	}

	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
	doc, found, err := c.GetOne("Artifact/legacy")
	if err != nil || !found {
		t.Fatalf("legacy artifact missing after migration: found=%v err=%v", found, err)
	}
	if _, legacy := doc["path"]; legacy {
		t.Fatalf("legacy path survived the move: %v", doc)
	}
	if str(doc, "locator") != "s3://bucket/x" {
		t.Fatalf("MoveClassProperty lost the locator value: %v", doc)
	}
	if str(doc, "kind") != "data" || str(doc, "at") != "2026-12-08T00:00:00Z" {
		t.Fatalf("migration changed unrelated artifact fields: %v", doc)
	}
	// Idempotent re-apply: state-checked skip + existing record.
	if err := m.Apply(c); err != nil {
		t.Fatalf("re-applying 007 must be a no-op: %v", err)
	}
	dry, err = m.DryRun(c)
	if err != nil {
		t.Fatal(err)
	}
	if dry.InstanceOperations != 0 || dry.SchemaOperations != 0 {
		t.Fatalf("007 on head must preview zero operations, got instance=%d schema=%d",
			dry.InstanceOperations, dry.SchemaOperations)
	}
	// Fresh init and migrated DB converge on the identical schema.
	fresh := testClient(t)
	if err := fresh.CreateDB("aglog migration 007 fresh", "fresh head schema"); err != nil {
		t.Fatal(err)
	}
	if err := fresh.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	migratedSchema, err := c.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	freshSchema, err := fresh.ListSchema()
	if err != nil {
		t.Fatal(err)
	}
	if !schemaDocsEqual(migratedSchema, freshSchema) {
		t.Fatalf("migrated schema != fresh schema:\n%s\nwant:\n%s",
			canonicalDocs(migratedSchema), canonicalDocs(freshSchema))
	}
}

func isSet(v any, class string) bool {
	m, ok := v.(map[string]any)
	return ok && m["@type"] == "Set" && m["@class"] == class
}
