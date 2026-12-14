// Package github contains the control plane's GitHub repository and webhook API; OAuth lives in Līdza.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type Client struct {
	HTTP *http.Client
	API  string
}

// APIError preserves GitHub's status code without copying a response body that
// could contain implementation details into operator-facing errors.
type APIError struct {
	Status int
}

func (e *APIError) Error() string { return fmt.Sprintf("GitHub API returned %d", e.Status) }

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (c *Client) api() string {
	if c.API != "" {
		return c.API
	}
	return "https://api.github.com"
}
func (c *Client) Request(ctx context.Context, token, method, path string, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api()+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client().Do(req)
	if err != nil {
		return errors.New("GitHub API unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return &APIError{Status: res.StatusCode}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

type Repository struct {
	InstallationID int64  `json:"installation_id,omitempty"`
	FullName       string `json:"full_name"`
	Private        bool   `json:"private"`
	DefaultBranch  string `json:"default_branch"`
}

func (c *Client) Repositories(ctx context.Context, token string, page int) ([]Repository, error) {
	var repos []Repository
	err := c.Request(ctx, token, "GET", "/user/repos?per_page=100&sort=updated&page="+strconv.Itoa(page), nil, &repos)
	return repos, err
}

// DeleteHook removes a repository webhook; one already gone is not an error.
func (c *Client) DeleteHook(ctx context.Context, token, repo string, id int64) error {
	err := c.Request(ctx, token, "DELETE", "/repos/"+repo+"/hooks/"+strconv.FormatInt(id, 10), nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == 404 {
		return nil
	}
	return err
}
func (c *Client) Hook(ctx context.Context, token, repo, callback, secret string, existing int64) (int64, error) {
	body := map[string]any{"name": "web", "active": true, "events": []string{"push", "pull_request"}, "config": map[string]string{"url": callback, "content_type": "json", "secret": secret, "insecure_ssl": "0"}}
	path := "/repos/" + repo + "/hooks"
	method := "POST"
	if existing != 0 {
		method = "PATCH"
		path += "/" + strconv.FormatInt(existing, 10)
	}
	var out struct {
		ID int64 `json:"id"`
	}
	err := c.Request(ctx, token, method, path, body, &out)
	return out.ID, err
}

// Tarball opens the gzip-compressed tar archive of one commit. GitHub answers
// with a redirect to a short-lived download address, which is followed once
// and without the token.
func (c *Client) Tarball(ctx context.Context, token, repo, ref string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.api()+"/repos/"+repo+"/tarball/"+url.PathEscape(ref), nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	// The archive can take longer than an API call; the context bounds it.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.HTTP != nil {
		client.Transport = c.HTTP.Transport
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("GitHub API unavailable")
	}
	if res.StatusCode == http.StatusOK {
		return res.Body, nil
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		return nil, &APIError{Status: res.StatusCode}
	}
	target, err := req.URL.Parse(res.Header.Get("Location"))
	if err != nil || res.Header.Get("Location") == "" || target.Scheme != "https" && c.API == "" {
		return nil, errors.New("GitHub returned an unusable archive address")
	}
	download, err := http.NewRequestWithContext(ctx, "GET", target.String(), nil)
	if err != nil {
		return nil, err
	}
	res, err = client.Do(download)
	if err != nil {
		return nil, errors.New("GitHub archive unavailable")
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, &APIError{Status: res.StatusCode}
	}
	return res.Body, nil
}
