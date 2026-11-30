package internal

import (
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
)

// WorkstreamData is the structured workstream payload (Desktop API /timeline).
// Slices are initialized empty so JSON is [] — never null (API contract, spec §3.1).
type WorkstreamData struct {
	Project    Project     `json:"project"`
	Sessions   []Session   `json:"sessions"`
	Activities []Activity  `json:"activities"`
	Knowledge  []Knowledge `json:"knowledge"`
}

// errProjectNotFound reports a missing (or non-Project) id; wraps ErrNotFound
// so the serve layer maps it to 404 via errors.Is, not message matching.
func errProjectNotFound(id string) error {
	return sentinelErrorf(ErrNotFound, "project %s not found", id)
}

// CollectWorkstream gathers a project's sessions, activities and knowledge,
// sorted per spec §3.2 (/timeline). days filters activities+knowledge only.
// Single data path for `aglog workstream` (markdown) and the Desktop API.
func CollectWorkstream(c *Client, projectID string, days int) (WorkstreamData, error) {
	raw, found, err := c.GetOne(projectID)
	if err != nil {
		return WorkstreamData{}, err
	}
	if !found || typeOf(raw) != "Project" {
		return WorkstreamData{}, errProjectNotFound(projectID)
	}
	project := parseProject(raw)
	sessions, err := c.Sessions()
	if err != nil {
		return WorkstreamData{}, err
	}
	activities, err := c.Activities()
	if err != nil {
		return WorkstreamData{}, err
	}
	knowledge, err := c.KnowledgeDocs()
	if err != nil {
		return WorkstreamData{}, err
	}

	d := WorkstreamData{Project: project,
		Sessions: []Session{}, Activities: []Activity{}, Knowledge: []Knowledge{}}
	sessIDs := map[string]bool{}
	for _, s := range sessions {
		if s.ProjectID() == projectID {
			d.Sessions = append(d.Sessions, s)
			sessIDs[s.ID()] = true
		}
	}
	actIDs := map[string]bool{}
	for _, a := range activities {
		if sessIDs[a.SessionID()] {
			d.Activities = append(d.Activities, a)
			actIDs[a.ID()] = true
		}
	}
	for _, k := range knowledge {
		if k.DiscoveredIn() != "" && actIDs[k.DiscoveredIn()] {
			d.Knowledge = append(d.Knowledge, k)
		}
	}
	sort.Slice(d.Sessions, func(i, j int) bool { return d.Sessions[i].StartedAt() < d.Sessions[j].StartedAt() })
	sort.Slice(d.Activities, func(i, j int) bool { return d.Activities[i].At() < d.Activities[j].At() })
	sort.Slice(d.Knowledge, func(i, j int) bool { return d.Knowledge[i].At() < d.Knowledge[j].At() })
	if days > 0 {
		cutoff := timeNowUTCAddDays(-days)
		d.Activities = activitiesAfter(d.Activities, cutoff)
		d.Knowledge = knowledgeAfter(d.Knowledge, cutoff)
	}
	return d, nil
}

// RenderWorkstream exports a project's workstream log as markdown.
// Pure function over already-scoped data — collection happens in CollectWorkstream.
func RenderWorkstream(project Project, sessions []Session, activities []Activity, knowledge []Knowledge) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Workstream: %s\n", project.Name())
	if d := project.Description(); d != "" {
		fmt.Fprintf(&b, "_%s_\n", d)
	}
	fmt.Fprintf(&b, "\n_%d session(s), %d activities, %d lesson(s) — generated %s_\n",
		len(sessions), len(activities), len(knowledge), nowUTC())

	fmt.Fprintf(&b, "\n## Sessions\n\n| Started | Agent | Summary |\n|---|---|---|\n")
	for _, s := range sessions {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", s.StartedAt(), s.AgentID(), s.Summary())
	}

	fmt.Fprintf(&b, "\n## Timeline\n")
	acts := append([]Activity{}, activities...)
	sort.Slice(acts, func(i, j int) bool { return acts[i].At() < acts[j].At() })
	for _, a := range acts {
		at := a.At()
		if len(at) >= 16 {
			at = at[:16] // 2026-11-29T10:00
		}
		fmt.Fprintf(&b, "\n### %s — %s: %s\n", at, a.Kind(), a.Summary())
		if d := a.Detail(); d != "" {
			fmt.Fprintf(&b, "\n%s\n", d)
		}
		if m := a.Mentions(); len(m) > 0 {
			fmt.Fprintf(&b, "- mentions: %s\n", strings.Join(m, ", "))
		}
		if p := a.Produced(); len(p) > 0 {
			fmt.Fprintf(&b, "- artifacts: %s\n", strings.Join(p, ", "))
		}
		fmt.Fprintf(&b, "- id: %s\n", a.ID())
	}

	fmt.Fprintf(&b, "\n## Knowledge\n")
	for _, k := range knowledge {
		fmt.Fprintf(&b, "\n- [%s] %s\n", k.ID(), k.Statement())
		if about := k.About(); len(about) > 0 {
			fmt.Fprintf(&b, "  - about: %s\n", strings.Join(about, ", "))
		}
		if sup := k.Supersedes(); sup != "" {
			fmt.Fprintf(&b, "  - supersedes: %s\n", sup)
		}
	}
	return b.String()
}

// CmdWorkstream prints a project's workstream markdown.
func CmdWorkstream(args []string) error {
	fs := flag.NewFlagSet("workstream", flag.ExitOnError)
	project := fs.String("project", "", "project name (default: current session's project)")
	days := fs.Int("days", 0, "limit activities/knowledge to the last N days (0 = all)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name := *project
	if name == "" {
		st, found, err := ReadState()
		if err != nil {
			return err
		}
		if !found {
			return errors.New("no --project and no active session in this directory")
		}
		name = st.Project
	}
	d, err := CollectWorkstream(NewClient(LoadConfig()), "Project/"+Slugify(name), *days)
	if err != nil {
		return err
	}
	fmt.Print(RenderWorkstream(d.Project, d.Sessions, d.Activities, d.Knowledge))
	return nil
}
