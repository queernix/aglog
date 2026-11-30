package internal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Client is a minimal TerminusDB REST client. Only the operations aglog needs —
// no query language, no branches, no third-party deps.
type Client struct {
	cfg Config
	hc  *http.Client
}

func NewClient(cfg Config) *Client {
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
