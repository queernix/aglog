package internal

import (
	"fmt"
	"time"
)

// Finding is one actionable curation finding (Desktop API /review, spec §3.2).
type Finding struct {
	Kind               string  `json:"kind"`
	Subject            string  `json:"subject"`
	Label              string  `json:"label"`
	Hint               string  `json:"hint"`
	SuggestedPredicate *string `json:"suggested_predicate"`
	SuggestedObject    *string `json:"suggested_object"`
	Severity           string  `json:"severity"`
}

// ReviewFindings is the structured review report (Desktop API /review).
type ReviewFindings struct {
	GeneratedAt  string         `json:"generated_at"`
	WindowDays   int            `json:"window_days"`
	Counts       map[string]int `json:"counts"`
	ConceptUsage map[string]int `json:"concept_usage"`
	Findings     []Finding      `json:"findings"`
}

func sptr(s string) *string { return &s }

// FetchReviewDocs gathers the five document types the review computation needs.
func FetchReviewDocs(c *Client) (projects []Project, sessions []Session, activities []Activity,
	knowledge []Knowledge, concepts []Concept, err error) {
	if projects, err = c.Projects(); err != nil {
		return
	}
	if sessions, err = c.Sessions(); err != nil {
		return
	}
	if activities, err = c.Activities(); err != nil {
		return
	}
	if knowledge, err = c.KnowledgeDocs(); err != nil {
		return
	}
	if concepts, err = c.Concepts(); err != nil {
		return
	}
	return
}

// BuildReviewFindings computes the deterministic curation findings.
// Single computation for the CLI's markdown report and the Desktop API.
func BuildReviewFindings(projects []Project, sessions []Session, activities []Activity,
	knowledge []Knowledge, concepts []Concept, now time.Time, days int) ReviewFindings {
	rf := ReviewFindings{
		GeneratedAt: now.Format(time.RFC3339),
		WindowDays:  days,
		Counts: map[string]int{
			"projects": len(projects), "sessions": len(sessions),
			"activities": len(activities), "knowledge": len(knowledge),
			"concepts": len(concepts),
		},
		ConceptUsage: map[string]int{},
		Findings:     []Finding{},
	}
	bump := func(ids []string) {
		for _, id := range ids {
			rf.ConceptUsage[id]++
		}
	}
	for _, a := range activities {
		bump(a.Mentions())
	}
	for _, k := range knowledge {
		bump(k.About())
	}

	for _, c := range concepts {
		if rf.ConceptUsage[c.ID()] == 0 {
			rf.Findings = append(rf.Findings, Finding{
				Kind: "orphan_concept", Subject: c.ID(), Label: c.Label(),
				Hint:               "Never mentioned by any activity or knowledge",
				SuggestedPredicate: sptr("mentions"), SuggestedObject: sptr(c.ID()),
				Severity: "info",
			})
		}
	}
	for _, k := range knowledge {
		if len(k.About()) == 0 {
			rf.Findings = append(rf.Findings, Finding{
				Kind: "knowledge_without_concepts", Subject: k.ID(),
				Label:              truncate(k.Statement(), 60),
				Hint:               "Link to one or more concepts",
				SuggestedPredicate: sptr("about"),
				Severity:           "info",
			})
		}
	}
	for _, a := range activities {
		if len(a.Mentions()) == 0 {
			rf.Findings = append(rf.Findings, Finding{
				Kind: "activity_without_mentions", Subject: a.ID(),
				Label:              truncate(a.Summary(), 60),
				Hint:               "Backfill mentions",
				SuggestedPredicate: sptr("mentions"),
				Severity:           "info",
			})
		}
	}
	cutoff := now.AddDate(0, 0, -days)
	for _, p := range projects {
		last := ""
		for _, s := range sessions {
			if s.ProjectID() == p.ID() {
				if t := s.StartedAt(); t > last { // RFC3339 sorts lexicographically
					last = t
				}
			}
		}
		if last == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339, last)
		if err == nil && ts.Before(cutoff) {
			rf.Findings = append(rf.Findings, Finding{
				Kind: "stale_project", Subject: p.ID(), Label: p.Name(),
				Hint:     fmt.Sprintf("No session in the last %d days", days),
				Severity: "info",
			})
		}
	}
	return rf
}
