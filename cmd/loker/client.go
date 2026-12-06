// Client subcommands (docs.md 8). Thin: HTTP calls only; every rule lives in the server.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type client struct {
	base, token string
	http        *http.Client
}

// newClient reads LOKER_URL and LOKER_TOKEN_FILE. Without the latter, token-evan is
// used if it exists; without any token only reads succeed.
func newClient() (*client, error) {
	c := &client{
		base: strings.TrimRight(os.Getenv("LOKER_URL"), "/"),
		http: &http.Client{
			Timeout: time.Minute,
			// A redirect must not carry the token elsewhere; the 3xx is reported as an error.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if c.base == "" {
		c.base = "http://127.0.0.1:9140"
	}
	file := os.Getenv("LOKER_TOKEN_FILE")
	explicit := file != ""
	if !explicit {
		config, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		file = filepath.Join(config, "loker", "token-evan")
	}
	b, err := os.ReadFile(file)
	switch {
	case !explicit && errors.Is(err, fs.ErrNotExist):
		return c, nil
	case err != nil:
		return nil, fmt.Errorf("token file: %w", err)
	}
	if c.token = strings.TrimSpace(string(b)); c.token == "" {
		return nil, fmt.Errorf("token file %s is empty", file)
	}
	return c, nil
}

// do sends one request. in is the JSON body (nil for none); version, if any, goes in If-Match.
func (c *client) do(ctx context.Context, method, path string, in any, version string) ([]byte, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if version != "" {
		req.Header.Set("If-Match", version)
	}
	if method == http.MethodPost {
		req.Header.Set("Idempotency-Key", rand.Text())
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return out, nil
	}
	var p struct {
		Type, Detail string
		Errors       []struct{ Location, Message string }
	}
	if json.Unmarshal(out, &p) != nil || p.Detail == "" {
		return nil, fmt.Errorf("%s %s: %s", method, path, res.Status)
	}
	for _, e := range p.Errors {
		p.Detail += "; " + e.Location + ": " + e.Message
	}
	return nil, fmt.Errorf("%s %s: %s: %s (%s)", method, path, res.Status, p.Detail, p.Type)
}

// command POSTs to resource+suffix with the resource's current version in If-Match.
func (c *client) command(ctx context.Context, resource, suffix string, in any) ([]byte, error) {
	b, err := c.do(ctx, http.MethodGet, resource, nil, "")
	if err != nil {
		return nil, err
	}
	var current struct{ Version int64 }
	if err := json.Unmarshal(b, &current); err != nil || current.Version == 0 {
		return nil, fmt.Errorf("GET %s: no version in the response", resource)
	}
	return c.do(ctx, http.MethodPost, resource+suffix, in, strconv.FormatInt(current.Version, 10))
}

// list reads every page.
func (c *client) list(ctx context.Context, path string, query url.Values) ([]byte, error) {
	query.Set("limit", "200")
	items := []json.RawMessage{}
	for {
		b, err := c.do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var page struct {
			Items      []json.RawMessage `json:"items"`
			NextCursor string            `json:"next_cursor"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return nil, fmt.Errorf("GET %s: %w", path, err)
		}
		items = append(items, page.Items...)
		if page.NextCursor == "" {
			return json.Marshal(map[string]any{"items": items})
		}
		query.Set("cursor", page.NextCursor)
	}
}
