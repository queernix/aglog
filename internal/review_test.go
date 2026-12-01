package internal

import (
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// seedReviewDocs builds the shared seed: one stale project (only an old
// session), one used concept, one orphan concept, one knowledge without
// concepts, one activity without mentions.
func seedReviewDocs() (projects []Project, sessions []Session, activities []Activity,
	knowledge []Knowledge, concepts []Concept) {
	projects = []Project{parseProject(map[string]any{"@id": "Project/stale", "name": "stale"})}
	sessions = []Session{
		parseSession(map[string]any{"@id": "Session/old", "project": "Project/stale",
			"started_at": "2026-08-01T10:00:00Z"}),
	}
	activities = []Activity{
		parseActivity(map[string]any{"@id": "Activity/a1", "kind": "fix", "summary": "s",
			"at": "2026-11-29T10:00:00Z", "mentions": []any{"Concept/used"}}),
		parseActivity(map[string]any{"@id": "Activity/a2", "kind": "fix", "summary": "lonely act",
			"at": "2026-11-29T10:00:00Z", "mentions": []any{}}),
	}
	knowledge = []Knowledge{
		parseKnowledge(map[string]any{"@id": "Knowledge/k1", "statement": "lonely lesson",
			"at": "2026-11-29T10:00:00Z", "about": []any{}}),
	}
	concepts = []Concept{
		parseConcept(map[string]any{"@id": "Concept/orphan", "label": "orphan"}),
		parseConcept(map[string]any{"@id": "Concept/used", "label": "used"}),
	}
	return
}

// TestReviewFromDocs preserves the intent of the old TestBuildReviewFindings:
// the same seed must yield the same findings, hints, suggestions and usage —
// now asserted on the pure composition (in-memory producer + renderer).
func TestReviewFromDocs(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects, sessions, activities, knowledge, concepts := seedReviewDocs()

	rf := ReviewFromDocs(projects, sessions, activities, knowledge, concepts, now, 30)
	byKind := map[string][]Finding{}
	for _, f := range rf.Findings {
		byKind[f.Kind] = append(byKind[f.Kind], f)
	}
	if len(byKind[KindOrphanConcept]) != 1 || byKind[KindOrphanConcept][0].Subject != "Concept/orphan" {
		t.Fatalf("orphans: %+v", rf.Findings)
	}
	if len(byKind[KindKnowledgeWithoutConcepts]) != 1 || byKind[KindKnowledgeWithoutConcepts][0].Subject != "Knowledge/k1" {
		t.Fatalf("knowledge: %+v", rf.Findings)
	}
	if len(byKind[KindStaleProject]) != 1 || byKind[KindStaleProject][0].Subject != "Project/stale" {
		t.Fatalf("stale: %+v", rf.Findings)
	}
	if rf.ConceptUsage["Concept/used"] != 1 {
		t.Fatalf("usage: %+v", rf.ConceptUsage)
	}
	// "used" must not be an orphan — prefill must point at the real orphan.
	f := byKind[KindOrphanConcept][0]
	if f.SuggestedObject == nil || *f.SuggestedObject != "Concept/orphan" || *f.SuggestedPredicate != "mentions" {
		t.Fatalf("orphan suggestion: %+v", f)
	}
	// counts assembled from the slices
	want := map[string]int{"projects": 1, "sessions": 1, "activities": 2, "knowledge": 1, "concepts": 2}
	if !reflect.DeepEqual(rf.Counts, want) {
		t.Fatalf("counts: %+v", rf.Counts)
	}
}

// TestFindingsFromDocs pins the in-memory producer rows: exactly one row per
// decision, kind/subject order (orphans → knowledge → activities → stale)
// and RAW labels (truncation belongs to the renderer, not the producer).
func TestFindingsFromDocs(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects, sessions, activities, knowledge, concepts := seedReviewDocs()

	data := FindingsFromDocs(projects, sessions, activities, knowledge, concepts, now, 30)
	want := []FindingData{
		{Kind: KindOrphanConcept, Subject: "Concept/orphan", Label: "orphan"},
		{Kind: KindKnowledgeWithoutConcepts, Subject: "Knowledge/k1", Label: "lonely lesson"},
		{Kind: KindActivityWithoutMentions, Subject: "Activity/a2", Label: "lonely act"},
		{Kind: KindStaleProject, Subject: "Project/stale", Label: "stale"},
	}
	if !reflect.DeepEqual(data, want) {
		t.Fatalf("rows: %+v", data)
	}
}

// TestRenderReviewFindings pins the pure renderer: FindingData → wire Finding
// mapping — hints, the 60-rune truncation, suggestion prefill per kind,
// severity, and the Counts/ConceptUsage presentation aggregates. The renderer
// must not invent or drop findings: one row in, one Finding out, in order.
func TestRenderReviewFindings(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects, sessions, activities, knowledge, concepts := seedReviewDocs()
	long := strings.Repeat("x", 100)

	data := []FindingData{
		{Kind: KindOrphanConcept, Subject: "Concept/orphan", Label: "orphan"},
		{Kind: KindKnowledgeWithoutConcepts, Subject: "Knowledge/k1", Label: long},
		{Kind: KindActivityWithoutMentions, Subject: "Activity/a1", Label: long},
		{Kind: KindStaleProject, Subject: "Project/stale", Label: "stale"},
	}
	rf := RenderReviewFindings(data, projects, sessions, activities, knowledge, concepts, now, 30)
	if len(rf.Findings) != 4 {
		t.Fatalf("renderer must map 1:1: %+v", rf.Findings)
	}

	f := rf.Findings[0] // orphan: suggests itself
	if f.Kind != KindOrphanConcept || f.Subject != "Concept/orphan" || f.Label != "orphan" ||
		f.Hint != "Never mentioned by any activity or knowledge" ||
		f.SuggestedPredicate == nil || *f.SuggestedPredicate != "mentions" ||
		f.SuggestedObject == nil || *f.SuggestedObject != "Concept/orphan" ||
		f.Severity != "info" {
		t.Fatalf("orphan mapping: %+v", f)
	}
	f = rf.Findings[1] // knowledge: about, null object, truncated label
	wantLabel := string([]rune(long)[:59]) + "…"
	if f.Kind != KindKnowledgeWithoutConcepts || f.Label != wantLabel ||
		f.Hint != "Link to one or more concepts" ||
		f.SuggestedPredicate == nil || *f.SuggestedPredicate != "about" ||
		f.SuggestedObject != nil || f.Severity != "info" {
		t.Fatalf("knowledge mapping: %+v", f)
	}
	f = rf.Findings[2] // activity: mentions, null object, truncated label
	if f.Kind != KindActivityWithoutMentions || f.Label != wantLabel ||
		f.Hint != "Backfill mentions" ||
		f.SuggestedPredicate == nil || *f.SuggestedPredicate != "mentions" ||
		f.SuggestedObject != nil || f.Severity != "info" {
		t.Fatalf("activity mapping: %+v", f)
	}
	f = rf.Findings[3] // stale: hint carries the window, no suggestion
	if f.Kind != KindStaleProject || f.Subject != "Project/stale" || f.Label != "stale" ||
		f.Hint != "No session in the last 30 days" ||
		f.SuggestedPredicate != nil || f.SuggestedObject != nil || f.Severity != "info" {
		t.Fatalf("stale mapping: %+v", f)
	}
	// presentation aggregates
	if rf.GeneratedAt != "2026-11-30T12:00:00Z" || rf.WindowDays != 30 {
		t.Fatalf("header: %+v", rf)
	}
	if rf.ConceptUsage["Concept/used"] != 1 || rf.ConceptUsage["Concept/orphan"] != 0 {
		t.Fatalf("usage: %+v", rf.ConceptUsage)
	}
	if rf.Counts["concepts"] != 2 || rf.Counts["activities"] != 2 {
		t.Fatalf("counts: %+v", rf.Counts)
	}
}

func TestBuildReviewReport(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	projects, sessions, activities, knowledge, concepts := seedReviewDocs()
	out := BuildReviewReport(projects, sessions, activities, knowledge, concepts, now, 30)
	for _, want := range []string{
		"Concept/orphan",
		"Knowledge/k1",
		"Project/stale", // stale: last session 2026-08-01
		"aglog link Activity/<id> mentions Concept/orphan",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report missing %q:\n%s", want, out)
		}
	}
}

// --- Live integration: reference query, AglogQuery pinning, production path ---

// seedReviewDB seeds an isolated throwaway DB with the review edge cases:
// stale/fresh/sessionless projects, a session without started_at, orphan and
// used concepts, knowledge with and without concepts, activities with and
// without mentions. Returns the fixed clock used for staleness.
func seedReviewDB(t *testing.T, c *Client) time.Time {
	t.Helper()
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	docs := []map[string]any{
		{"@type": "Agent", "@id": "Agent/hermes", "name": "hermes"},
		{"@type": "Project", "@id": "Project/stale", "name": "stale"},
		{"@type": "Project", "@id": "Project/fresh", "name": "fresh"},
		{"@type": "Project", "@id": "Project/nosessions", "name": "no sessions"},
		{"@type": "Project", "@id": "Project/nostart", "name": "no start"},
		// stale: only sessions older than the 30-day cutoff
		{"@type": "Session", "@id": "Session/old1", "agent": "Agent/hermes",
			"project": "Project/stale", "started_at": "2026-08-01T10:00:00Z"},
		{"@type": "Session", "@id": "Session/old2", "agent": "Agent/hermes",
			"project": "Project/stale", "started_at": "2026-07-01T10:00:00Z"},
		{"@type": "Session", "@id": "Session/new", "agent": "Agent/hermes",
			"project": "Project/fresh", "started_at": "2026-11-29T10:00:00Z"},
		// session without started_at must NOT make its project stale
		{"@type": "Session", "@id": "Session/nostart", "agent": "Agent/hermes",
			"project": "Project/nostart"},
		{"@type": "Activity", "@id": "Activity/a1", "kind": "fix", "summary": "s",
			"at": "2026-11-29T10:00:00Z", "session": "Session/new",
			"mentions": []any{"Concept/used"}, "produced": []any{}},
		{"@type": "Activity", "@id": "Activity/a2", "kind": "fix", "summary": "lonely act",
			"at": "2026-11-29T10:00:00Z", "session": "Session/new",
			"mentions": []any{}, "produced": []any{}},
		{"@type": "Knowledge", "@id": "Knowledge/k1", "statement": "lonely lesson",
			"at": "2026-11-29T10:00:00Z", "about": []any{}},
		{"@type": "Knowledge", "@id": "Knowledge/k2", "statement": "attached lesson",
			"at": "2026-11-29T10:00:00Z", "about": []any{"Concept/used"}},
		{"@type": "Concept", "@id": "Concept/orphan", "label": "orphan"},
		{"@type": "Concept", "@id": "Concept/used", "label": "used"},
	}
	if _, err := c.Post(docs, "aglog", "seed review db", false); err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
}

// wantReviewRows is the expected findings-as-data for seedReviewDB in the
// canonical comparison order (kind, then subject): exactly the four
// findings, none of the edge-case false positives (fresh, sessionless,
// startless projects must stay silent).
var wantReviewRows = []FindingData{
	{Kind: KindActivityWithoutMentions, Subject: "Activity/a2", Label: "lonely act"},
	{Kind: KindKnowledgeWithoutConcepts, Subject: "Knowledge/k1", Label: "lonely lesson"},
	{Kind: KindOrphanConcept, Subject: "Concept/orphan", Label: "orphan"},
	{Kind: KindStaleProject, Subject: "Project/stale", Label: "stale"},
}

// TestReviewReferenceQuery executes the reference WOQL queries against a
// seeded live DB and requires findings-as-data EQUAL to the in-memory
// producer over the same seed — the two producers must agree.
func TestReviewReferenceQuery(t *testing.T) {
	c := testClient(t)
	now := seedReviewDB(t, c)

	rowsWoql, err := FindingsViaWoql(c, now, 30)
	if err != nil {
		t.Fatal(err)
	}
	projects, sessions, activities, knowledge, concepts, err := FetchReviewDocs(c)
	if err != nil {
		t.Fatal(err)
	}
	rowsMem := FindingsFromDocs(projects, sessions, activities, knowledge, concepts, now, 30)

	sortRows := func(rows []FindingData) []FindingData {
		out := append([]FindingData{}, rows...)
		sort.Slice(out, func(i, j int) bool {
			if out[i].Kind != out[j].Kind {
				return out[i].Kind < out[j].Kind
			}
			return out[i].Subject < out[j].Subject
		})
		return out
	}
	if got := sortRows(rowsWoql); !reflect.DeepEqual(got, wantReviewRows) {
		t.Fatalf("reference query rows:\n got %+v\nwant %+v", got, wantReviewRows)
	}
	if got := sortRows(rowsMem); !reflect.DeepEqual(got, wantReviewRows) {
		t.Fatalf("in-memory rows:\n got %+v\nwant %+v", got, wantReviewRows)
	}
}

// TestReviewQueryASTIsParametric pins the stored shape: only the stale check
// references the Cutoff variable, and the serialized bundle is stable.
func TestReviewQueryASTIsParametric(t *testing.T) {
	ast := ReviewQueryAST()
	if len(ast) != 4 {
		t.Fatalf("expected 4 reference queries, got %d", len(ast))
	}
	encoded := ReviewQueryJSON()
	if !strings.Contains(encoded, `"Cutoff"`) {
		t.Fatal("stale query must reference the Cutoff variable")
	}
	// The cutoff variable appears exactly once — in the stale query's Gte.
	if n := strings.Count(encoded, ReviewQueryCutoff); n != 1 {
		t.Fatalf("Cutoff referenced %d times, want 1", n)
	}
	if encoded != ReviewQueryJSON() {
		t.Fatal("ReviewQueryJSON must be deterministic")
	}
}

// TestEnsureAglogQuery pins the upsert: creates AglogQuery/<name>, is a
// no-op when current, and replaces when version or AST drift.
func TestEnsureAglogQuery(t *testing.T) {
	c := testClient(t)
	if err := c.CreateDB("aglog test", "throwaway"); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplySchema(SchemaDocs()); err != nil {
		t.Fatal(err)
	}
	ast := ReviewQueryJSON()
	if err := EnsureAglogQuery(c, ReviewQueryName, ReviewQueryVersion, ast); err != nil {
		t.Fatal(err)
	}
	doc, found, err := c.GetOne("AglogQuery/" + ReviewQueryName)
	if err != nil || !found {
		t.Fatalf("pinned doc missing: found=%v err=%v", found, err)
	}
	if str(doc, "name") != ReviewQueryName || str(doc, "ast") != ast {
		t.Fatalf("pinned doc: %+v", doc)
	}
	if v, ok := doc["version"].(float64); !ok || int(v) != ReviewQueryVersion {
		t.Fatalf("pinned version: %+v", doc["version"])
	}
	// idempotent: re-ensure keeps the same content
	if err := EnsureAglogQuery(c, ReviewQueryName, ReviewQueryVersion, ast); err != nil {
		t.Fatal(err)
	}
	doc2, _, _ := c.GetOne("AglogQuery/" + ReviewQueryName)
	if !reflect.DeepEqual(doc, doc2) {
		t.Fatalf("re-ensure changed the doc:\n%+v\n%+v", doc, doc2)
	}
	// drift: a newer version replaces the stored copy
	if err := EnsureAglogQuery(c, ReviewQueryName, ReviewQueryVersion+1, ast); err != nil {
		t.Fatal(err)
	}
	doc3, _, _ := c.GetOne("AglogQuery/" + ReviewQueryName)
	if v, _ := doc3["version"].(float64); int(v) != ReviewQueryVersion+1 {
		t.Fatalf("version bump not stored: %+v", doc3)
	}
	// and the repo version restores itself
	if err := EnsureAglogQuery(c, ReviewQueryName, ReviewQueryVersion, ast); err != nil {
		t.Fatal(err)
	}
	doc4, _, _ := c.GetOne("AglogQuery/" + ReviewQueryName)
	if !reflect.DeepEqual(doc, doc4) {
		t.Fatalf("restore mismatch:\n%+v\n%+v", doc, doc4)
	}
}

// TestBuildReviewFindingsProduction exercises the production composition
// end-to-end against the live DB: pin, reference queries, renderer.
func TestBuildReviewFindingsProduction(t *testing.T) {
	c := testClient(t)
	now := seedReviewDB(t, c)

	rf, err := BuildReviewFindings(c, now, 30)
	if err != nil {
		t.Fatal(err)
	}
	projects, sessions, activities, knowledge, concepts, err := FetchReviewDocs(c)
	if err != nil {
		t.Fatal(err)
	}
	want := ReviewFromDocs(projects, sessions, activities, knowledge, concepts, now, 30)
	if rf.GeneratedAt != want.GeneratedAt || rf.WindowDays != want.WindowDays ||
		!reflect.DeepEqual(rf.Counts, want.Counts) || !reflect.DeepEqual(rf.ConceptUsage, want.ConceptUsage) {
		t.Fatalf("production report header/counts differ:\n got %+v\nwant %+v", rf, want)
	}
	sortFindings := func(fs []Finding) []Finding {
		out := append([]Finding{}, fs...)
		sort.Slice(out, func(i, j int) bool {
			if out[i].Kind != out[j].Kind {
				return out[i].Kind < out[j].Kind
			}
			return out[i].Subject < out[j].Subject
		})
		return out
	}
	if !reflect.DeepEqual(sortFindings(rf.Findings), sortFindings(want.Findings)) {
		t.Fatalf("production findings differ:\n got %+v\nwant %+v", rf.Findings, want.Findings)
	}
	// the reference query document was pinned as a side effect
	if _, found, err := c.GetOne("AglogQuery/" + ReviewQueryName); err != nil || !found {
		t.Fatalf("AglogQuery not pinned: found=%v err=%v", found, err)
	}
}
