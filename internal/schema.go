package internal

// SchemaDocs is the canonical agentlog schema: 7 classes, all UuidV7 keys
// (caller-supplied @id allowed; server mints time-ordered ids when omitted).
// Required Set properties must be present on insert (empty array is legal).
func SchemaDocs() []map[string]any {
	opt := func(class string) map[string]any { return map[string]any{"@type": "Optional", "@class": class} }
	set := func(class string) map[string]any { return map[string]any{"@type": "Set", "@class": class} }
	key := map[string]any{"@type": "UuidV7"}

	return []map[string]any{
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
			"related_to": set("Activity")},

		{"@type": "Class", "@id": "Concept", "@key": key,
			"label":       "xsd:string",
			"description": opt("xsd:string")},

		{"@type": "Class", "@id": "Knowledge", "@key": key,
			"statement":     "xsd:string",
			"detail":        opt("xsd:string"),
			"at":            "xsd:dateTime",
			"discovered_in": opt("Activity"),
			"about":         set("Concept"),
			"supersedes":    opt("Knowledge")},

		{"@type": "Class", "@id": "Artifact", "@key": key,
			"path": "xsd:string",
			"kind": opt("xsd:string"),
			"at":   "xsd:dateTime"},
	}
}
