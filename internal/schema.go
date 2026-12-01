package internal

// SchemaDocs is the canonical agentlog schema: the @context document (the
// store_indices gate for automatic indexing) plus 7 classes, all UuidV7 keys
// (caller-supplied @id allowed; server mints time-ordered ids when omitted).
// Required Set properties must be present on insert (empty array is legal).
//
// Search (TerminusDB 12.1 vectorlink): the @context carries
// @metadata.terminusdb.options ["store_indices"], and each searchable class
// carries an @metadata.embedding block — a GraphQL query that fetches the
// fields by full IRI ($id is the document's expanded IRI, e.g.
// terminusdb:///data/Knowledge/...) and a Handlebars template that renders
// them into the text that gets embedded. No commas between GraphQL fields
// (the parser rejects them).
func SchemaDocs() []map[string]any {
	opt := func(class string) map[string]any { return map[string]any{"@type": "Optional", "@class": class} }
	set := func(class string) map[string]any { return map[string]any{"@type": "Set", "@class": class} }
	key := map[string]any{"@type": "UuidV7"}
	embedding := func(query, template string) map[string]any {
		return map[string]any{"embedding": map[string]any{"query": query, "template": template}}
	}

	return []map[string]any{
		// The @context document always exists in the schema graph (CreateDB
		// mints it); rc3 rejects POSTing it ("Inserting contexts is not
		// allowed without a 'full replace'"), so ApplySchema PUTs it.
		{"@type": "@context",
			"@base":   "terminusdb:///data/",
			"@schema": "terminusdb:///schema#",
			"@metadata": map[string]any{
				"terminusdb": map[string]any{"options": []string{"store_indices"}},
			}},

		{"@type": "Class", "@id": "Agent", "@key": key,
			"name":        "xsd:string",
			"description": opt("xsd:string")},

		{"@type": "Class", "@id": "Project", "@key": key,
			"name":        "xsd:string",
			"description": opt("xsd:string"),
			"status":      opt("xsd:string"),
			"started_at":  opt("xsd:dateTime")},

		{"@type": "Class", "@id": "Session", "@key": key,
			"agent":      "Agent",
			"project":    opt("Project"),
			"started_at": opt("xsd:dateTime"),
			"ended_at":   opt("xsd:dateTime"),
			"summary":    opt("xsd:string"),
			"cwd":        opt("xsd:string")},

		{"@type": "Class", "@id": "Activity", "@key": key,
			"kind":       "xsd:string",
			"summary":    "xsd:string",
			"detail":     opt("xsd:string"),
			"at":         "xsd:dateTime",
			"session":    "Session",
			"part_of":    opt("Activity"),
			"mentions":   set("Concept"),
			"produced":   set("Artifact"),
			"related_to": set("Activity"),
			"@metadata": embedding(
				"query($id: ID){ Activity(id: $id) { summary detail } }",
				"{{summary}}. {{detail}}")},

		{"@type": "Class", "@id": "Concept", "@key": key,
			"label":       "xsd:string",
			"description": opt("xsd:string")},

		{"@type": "Class", "@id": "Knowledge", "@key": key,
			"statement":     "xsd:string",
			"detail":        opt("xsd:string"),
			"at":            "xsd:dateTime",
			"discovered_in": opt("Activity"),
			"about":         set("Concept"),
			"supersedes":    opt("Knowledge"),
			"@metadata": embedding(
				"query($id: ID){ Knowledge(id: $id) { statement detail } }",
				"{{statement}}. {{detail}}")},

		{"@type": "Class", "@id": "Artifact", "@key": key,
			"path": "xsd:string",
			"kind": opt("xsd:string"),
			"at":   "xsd:dateTime"},
	}
}
