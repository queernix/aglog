package internal

// Revision-aware reads (Desktop API M2.12, plan Task 21 Step 2f — the
// server half): /meta's revision field, the GET /api/v1/revisions
// endpoint, and the commit DTO both share. The ref-pinning plumbing
// (document API path form + WOQL path form, verified live on
// 12.1.0-rc3) lives in client.go.

import (
	"net/http"
	"sort"
	"strconv"
	"time"
)

// Commit is one TerminusDB commit as /api/log serves it (parsed by
// Client.Log): the identifier is the commit id usable as a ref
// (local/commit/<id>), the timestamp unix epoch seconds (fractional).
type Commit struct {
	ID        string
	Timestamp float64
	Author    string
	Message   string
}

// RevisionJSON is one /revisions wire row (spec §3.2): the commit id,
// an RFC 3339 UTC timestamp, the author and the commit message.
type RevisionJSON struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Author    string `json:"author"`
	Message   string `json:"message"`
}

// ?limit bounds (spec §3.2 parameter table): the default and the hard
// cap. Coercion follows the ?k precedent — non-integer or <1 → default;
// values above the cap clamp to it (never an error).
const (
	revisionsLimitDefault = 50
	revisionsLimitMax     = 500
)

// revisionsLimit parses ?limit per the spec §3.2 coercion. Atoi, not
// Sscanf — Sscanf silently partial-parses "7abc" to 7 (the days lesson).
func revisionsLimit(r *http.Request) int {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return revisionsLimitDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return revisionsLimitDefault
	}
	return min(n, revisionsLimitMax)
}

// buildRevisions maps commits to the wire DTO, newest-first, applying
// limit after ordering (limit <= 0 means no cap — used by callers that
// pre-bound the window, e.g. the server-side ?count). Deterministic:
// ordered by timestamp descending, stable so same-timestamp commits keep
// the log's own order; timestamps serialize as RFC 3339 UTC
// (RFC3339Nano — fractional seconds preserved, trailing zeros trimmed
// deterministically).
func buildRevisions(commits []Commit, limit int) []RevisionJSON {
	sorted := append([]Commit(nil), commits...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Timestamp > sorted[j].Timestamp })
	out := []RevisionJSON{}
	for _, cm := range sorted {
		if limit > 0 && len(out) >= limit {
			break
		}
		sec := int64(cm.Timestamp)
		nsec := int64((cm.Timestamp - float64(sec)) * 1e9)
		out = append(out, RevisionJSON{
			ID:        cm.ID,
			Timestamp: time.Unix(sec, nsec).UTC().Format(time.RFC3339Nano),
			Author:    cm.Author,
			Message:   cm.Message,
		})
	}
	return out
}

// FetchRevisions collects the commit history and renders the /revisions
// wire payload: the server-side ?count bound makes the log fetch cheap
// for small limits, and buildRevisions applies the client-visible limit
// deterministically afterwards.
func FetchRevisions(c *Client, limit int) ([]RevisionJSON, error) {
	commits, err := c.Log(limit)
	if err != nil {
		return nil, err
	}
	return buildRevisions(commits, limit), nil
}
