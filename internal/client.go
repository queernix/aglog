package internal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a minimal TerminusDB REST client. Only the operations aglog needs —
// no query language, no branches, no third-party deps.
type Client struct {
	cfg Config
	hc  *http.Client
}

func NewClient(cfg Config) *Client {
	// A trailing slash on the base URL would double every request path
	// (http://host//api/...); trim it once here.
	cfg.URL = strings.TrimSuffix(cfg.URL, "/")
	return &Client{cfg: cfg, hc: &http.Client{Timeout: 30 * time.Second}}
}

func (c *Client) dbPath() string  { return "/api/db/" + c.cfg.Account + "/" + c.cfg.DB }
func (c *Client) docPath() string { return "/api/document/" + c.cfg.Account + "/" + c.cfg.DB }

// do issues one API call and returns the raw response body and status.
func (c *Client) do(method, path string, params url.Values, body any) ([]byte, int, error) {
	u := c.cfg.URL + path
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		return nil, 0, err
	}
	req.SetBasicAuth(c.cfg.User, c.cfg.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

func apiErr(action string, status int, body []byte) error {
	return fmt.Errorf("%s: HTTP %d: %s", action, status, truncate(string(body), 400))
}

// Ping reports whether the TerminusDB server answers.
func (c *Client) Ping() bool {
	_, status, err := c.do("GET", "/api/info", nil, nil)
	return err == nil && status == 200
}

// DBExists reports whether the configured database exists.
func (c *Client) DBExists() (bool, error) {
	_, status, err := c.do("GET", c.dbPath(), url.Values{"verbose": {"true"}}, nil)
	if err != nil {
		return false, err
	}
	return status == 200, nil
}

// CreateDB creates the database; nil if it already exists.
func (c *Client) CreateDB(label, comment string) error {
	if ok, err := c.DBExists(); err != nil {
		return err
	} else if ok {
		return nil
	}
	body := map[string]any{"label": label, "comment": comment, "schema": true}
	data, status, err := c.do("POST", c.dbPath(), nil, body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiErr("create db "+c.dbPath(), status, data)
	}
	return nil
}

// DeleteDB removes the database (used by tests and rollbacks).
func (c *Client) DeleteDB() error {
	data, status, err := c.do("DELETE", c.dbPath(), nil, nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiErr("delete db "+c.dbPath(), status, data)
	}
	return nil
}

// ApplySchema applies the class documents to the schema graph. Idempotent:
// existing classes are PUT (full replacement), missing ones POSTed. TerminusDB
// v12 rejects POST+overwrite on the schema graph (DocumentIdAlreadyExists)
// and PUT 404s on missing docs — create is POST, update is PUT (schema CRUD
// docs); the split is computed client-side from the current schema.
func (c *Client) ApplySchema(docs []map[string]any) error {
	existing, err := c.ListSchema()
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, d := range existing {
		if typeOf(d) == "Class" {
			have[idOf(d)] = true
		}
	}
	params := url.Values{
		"graph_type": {"schema"},
		"author":     {"aglog"},
		"message":    {"apply agentlog schema"},
	}
	var create, replace []map[string]any
	for _, d := range docs {
		if have[idOf(d)] {
			replace = append(replace, d)
		} else {
			create = append(create, d)
		}
	}
	if len(create) > 0 {
		data, status, err := c.do("POST", c.docPath(), params, create)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return apiErr("apply schema (create)", status, data)
		}
	}
	if len(replace) > 0 {
		data, status, err := c.do("PUT", c.docPath(), params, replace)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return apiErr("apply schema (replace)", status, data)
		}
	}
	return nil
}

// Post inserts instance documents and returns the created ids.
func (c *Client) Post(docs []map[string]any, author, message string, overwrite bool) ([]string, error) {
	params := url.Values{"author": {author}, "message": {message}}
	if overwrite {
		params.Set("overwrite", "true")
	}
	data, status, err := c.do("POST", c.docPath(), params, docs)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, apiErr("post documents", status, data)
	}
	var ids []string
	if err := json.Unmarshal(data, &ids); err != nil {
		return nil, fmt.Errorf("decode ids: %w; body: %s", err, truncate(string(data), 300))
	}
	for i, id := range ids {
		ids[i] = trimBase(id)
	}
	return ids, nil
}

// trimBase strips the document @base prefix (terminusdb:///data/) that
// TerminusDB v12 returns in created ids, so callers work with bare
// relative ids (Agent/hermes) everywhere.
func trimBase(id string) string {
	const docBase = "terminusdb:///data/"
	return strings.TrimPrefix(id, docBase)
}

// List returns all instance documents of one type.
func (c *Client) List(docType string) ([]map[string]any, error) {
	params := url.Values{"type": {docType}, "as_list": {"true"}, "unfold": {"false"}}
	data, status, err := c.do("GET", c.docPath(), params, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, apiErr("list "+docType, status, data)
	}
	var docs []map[string]any
	if err := json.Unmarshal(data, &docs); err != nil {
		return nil, fmt.Errorf("decode list %s: %w; body: %s", docType, err, truncate(string(data), 300))
	}
	return docs, nil
}

// GetOne fetches a single document by id; found=false when absent.
func (c *Client) GetOne(id string) (map[string]any, bool, error) {
	params := url.Values{"id": {id}, "as_list": {"true"}, "unfold": {"false"}}
	data, status, err := c.do("GET", c.docPath(), params, nil)
	if err != nil {
		return nil, false, err
	}
	if status < 200 || status >= 300 {
		return nil, false, apiErr("get "+id, status, data)
	}
	var docs []map[string]any
	if err := json.Unmarshal(data, &docs); err != nil {
		return nil, false, fmt.Errorf("decode %s: %w; body: %s", id, err, truncate(string(data), 300))
	}
	if len(docs) == 0 {
		return nil, false, nil
	}
	return docs[0], true, nil
}

// Replace PUTs a full replacement document (fetch first — PUT replaces wholesale).
func (c *Client) Replace(doc map[string]any, author, message string) error {
	params := url.Values{"author": {author}, "message": {message}}
	data, status, err := c.do("PUT", c.docPath(), params, doc)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiErr("replace "+str(doc, "@id"), status, data)
	}
	return nil
}

// ListSchema returns the schema graph documents.
func (c *Client) ListSchema() ([]map[string]any, error) {
	params := url.Values{"graph_type": {"schema"}, "as_list": {"true"}}
	data, status, err := c.do("GET", c.docPath(), params, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, apiErr("list schema", status, data)
	}
	var docs []map[string]any
	if err := json.Unmarshal(data, &docs); err != nil {
		return nil, err
	}
	return docs, nil
}

// listAs fetches one document type and parses it into the typed model.
func listAs[T Document](c *Client, docType string, parse func(map[string]any) T) ([]T, error) {
	raw, err := c.List(docType)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(raw))
	for _, r := range raw {
		out = append(out, parse(r))
	}
	return out, nil
}

// Agents returns every Agent document, parsed into the typed model.
func (c *Client) Agents() ([]Agent, error) { return listAs(c, "Agent", parseAgent) }

// Projects returns every Project document, parsed into the typed model.
func (c *Client) Projects() ([]Project, error) { return listAs(c, "Project", parseProject) }

// Sessions returns every Session document, parsed into the typed model.
func (c *Client) Sessions() ([]Session, error) { return listAs(c, "Session", parseSession) }

// Activities returns every Activity document, parsed into the typed model.
func (c *Client) Activities() ([]Activity, error) { return listAs(c, "Activity", parseActivity) }

// KnowledgeDocs returns every Knowledge document, parsed into the typed model.
func (c *Client) KnowledgeDocs() ([]Knowledge, error) { return listAs(c, "Knowledge", parseKnowledge) }

// Concepts returns every Concept document, parsed into the typed model.
func (c *Client) Concepts() ([]Concept, error) { return listAs(c, "Concept", parseConcept) }

// Artifacts returns every Artifact document, parsed into the typed model.
func (c *Client) Artifacts() ([]Artifact, error) { return listAs(c, "Artifact", parseArtifact) }
