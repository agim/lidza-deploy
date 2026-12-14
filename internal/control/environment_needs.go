package control

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agim/lidza-deploy/internal/agent"
	"github.com/agim/lidza-deploy/internal/envscan"
)

// What an application's source says it needs from its environment: the
// repository's archive is read once through the GitHub API and scanned for
// the variables the code uses (internal/envscan). The new-application wizard
// and an application's Environment tab show what is not set yet.

const (
	needsTimeout     = 40 * time.Second
	needsArchiveSize = 128 << 20 // compressed bytes read at most
	needsScanSize    = 48 << 20  // source bytes scanned at most
	needsScanFiles   = 8000
)

// EnvironmentNeed is one variable the source reads.
type EnvironmentNeed struct {
	envscan.Variable
	Set bool `json:"set"`
}

// RailsCredentialsNeed describes a committed encrypted credentials file.
type RailsCredentialsNeed struct {
	File string `json:"file"`
	// Read: the source reads credentials, so the key is needed to start.
	Read bool `json:"read"`
	// State is envscan's master key state; empty when no key was tested.
	State string `json:"state,omitempty"`
}

// EnvironmentNeeds is the scan of one commit.
type EnvironmentNeeds struct {
	Repository string                `json:"repository"`
	Branch     string                `json:"branch"`
	Commit     string                `json:"commit"`
	Variables  []EnvironmentNeed     `json:"variables"`
	Rails      *RailsCredentialsNeed `json:"rails_credentials,omitempty"`
	// Partial: the repository was too large to read completely.
	Partial bool `json:"partial,omitempty"`

	credentials []byte
}

type needsCacheEntry struct {
	expires time.Time
	value   EnvironmentNeeds
}

var needsCache = struct {
	sync.Mutex
	entries map[string]needsCacheEntry
}{entries: map[string]needsCacheEntry{}}

// scanArchive scans a gzip-compressed tar archive whose entries sit under one
// top-level directory, as GitHub writes them. Only files under directory are
// read.
func scanArchive(archive io.Reader, directory string) (*envscan.Scanner, bool, error) {
	zipped, err := gzip.NewReader(io.LimitReader(archive, needsArchiveSize))
	if err != nil {
		return nil, false, err
	}
	defer zipped.Close()
	scanner := &envscan.Scanner{}
	files, total, partial := 0, int64(0), false
	directory = strings.Trim(directory, "/")
	reader := tar.NewReader(zipped)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// A truncated archive still yields what was read before the limit.
			if files > 0 {
				return scanner, true, nil
			}
			return nil, false, err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		_, name, ok := strings.Cut(path.Clean("/" + header.Name)[1:], "/")
		if !ok {
			continue
		}
		if directory != "" {
			if name, ok = strings.CutPrefix(name, directory+"/"); !ok {
				continue
			}
		}
		if !envscan.Wanted(name) || header.Size > envscan.MaxFileSize {
			continue
		}
		if files >= needsScanFiles || total+header.Size > needsScanSize {
			partial = true
			break
		}
		content, err := io.ReadAll(io.LimitReader(reader, envscan.MaxFileSize+1))
		if err != nil {
			if files > 0 {
				return scanner, true, nil
			}
			return nil, false, err
		}
		files++
		total += int64(len(content))
		scanner.Add(name, content)
	}
	return scanner, partial, nil
}

// environmentNeeds scans the head of a branch. The result carries no values.
func (c *Control) environmentNeeds(ctx context.Context, repo, branch, directory string, installation int64) (EnvironmentNeeds, error) {
	if c.cfg.GitHub == nil {
		return EnvironmentNeeds{}, errors.New("connect GitHub first")
	}
	token, err := c.tokenFor(ctx, Application{Repository: repo, GitHubInstallation: installation})
	if err != nil {
		return EnvironmentNeeds{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, needsTimeout)
	defer cancel()
	g := githubRepository{client: c.cfg.GitHub, token: token, repo: repo}
	if branch == "" {
		var info struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := g.get(ctx, "", &info); err != nil || info.DefaultBranch == "" {
			return EnvironmentNeeds{}, errors.New("repository unavailable; check that the GitHub App can read it")
		}
		branch = info.DefaultBranch
	}
	var head struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := g.get(ctx, "/branches/"+escapeGitHubPath(branch), &head); err != nil || head.Commit.SHA == "" {
		if githubNotFound(err) {
			return EnvironmentNeeds{}, fmt.Errorf("branch %s was not found", branch)
		}
		return EnvironmentNeeds{}, errors.New("branch unavailable; check repository access")
	}
	key := fmt.Sprintf("%p|%d|%s|%s|%s", c, installation, repo, head.Commit.SHA, directory)
	now := time.Now()
	needsCache.Lock()
	if entry, ok := needsCache.entries[key]; ok && now.Before(entry.expires) {
		needsCache.Unlock()
		entry.value.Branch = branch
		return entry.value, nil
	}
	needsCache.Unlock()

	archive, err := c.cfg.GitHub.Tarball(ctx, token, repo, head.Commit.SHA)
	if err != nil {
		return EnvironmentNeeds{}, errors.New("the repository's source could not be downloaded; retry")
	}
	defer archive.Close()
	scanner, partial, err := scanArchive(archive, directory)
	if err != nil {
		if ctx.Err() != nil {
			return EnvironmentNeeds{}, errors.New("reading the repository timed out; retry")
		}
		return EnvironmentNeeds{}, errors.New("the repository's source could not be read; retry")
	}
	out := EnvironmentNeeds{Repository: repo, Branch: branch, Commit: head.Commit.SHA, Partial: partial, Variables: []EnvironmentNeed{}}
	for _, v := range scanner.Variables() {
		out.Variables = append(out.Variables, EnvironmentNeed{Variable: v})
	}
	if file, content, read := scanner.RailsCredentials(); file != "" {
		out.Rails = &RailsCredentialsNeed{File: file, Read: read}
		out.credentials = content
	}

	needsCache.Lock()
	defer needsCache.Unlock()
	for k, entry := range needsCache.entries {
		if !now.Before(entry.expires) || len(needsCache.entries) >= detectCacheEntries {
			delete(needsCache.entries, k)
		}
	}
	needsCache.entries[key] = needsCacheEntry{expires: now.Add(detectCacheTTL), value: out}
	return out, nil
}

// withSet returns a copy of the needs with the given names marked as set.
func (n EnvironmentNeeds) withSet(names []string) EnvironmentNeeds {
	n.Variables = slices.Clone(n.Variables)
	for i := range n.Variables {
		n.Variables[i].Set = slices.Contains(names, n.Variables[i].Name)
	}
	if n.Rails != nil {
		rails := *n.Rails
		n.Rails = &rails
	}
	return n
}

type needsQuery struct {
	Repository   string `json:"repository"`
	Branch       string `json:"branch"`
	Directory    string `json:"directory"`
	Installation int64  `json:"installation"`
	Key          string `json:"key"`
}

func (q *needsQuery) validate() error {
	q.Directory = strings.Trim(q.Directory, "/")
	switch {
	case !githubRepositoryName.MatchString(q.Repository) || strings.Contains(q.Repository, ".."):
		return errors.New("enter a GitHub owner/repository")
	case q.Branch != "" && !validBranchName(q.Branch):
		return errors.New("invalid branch")
	case q.Directory != "" && (len(q.Directory) > 200 || !sourceDirectoryName.MatchString(q.Directory) || path.Clean(q.Directory) != q.Directory || strings.HasPrefix(q.Directory, "../") || q.Directory == ".."):
		return errors.New("the repository directory must stay inside the repository")
	case q.Installation < 0:
		return errors.New("invalid GitHub installation")
	}
	return nil
}

func (c *Control) resolveInstallation(ctx context.Context, q *needsQuery) {
	if q.Installation != 0 {
		return
	}
	if cfg := c.githubApp(); cfg != nil && c.cfg.GitHub != nil {
		if id, err := c.cfg.GitHub.RepositoryInstallation(ctx, cfg.App, q.Repository); err == nil && cfg.Installations[id] != "" {
			q.Installation = id
		}
	}
}

// repositoryEnvironment answers the wizard: what the chosen repository reads.
func (c *Control) repositoryEnvironment(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	q := needsQuery{Repository: values.Get("repository"), Branch: values.Get("branch"), Directory: values.Get("directory")}
	if raw := values.Get("installation"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			agent.Fail(w, 400, errors.New("invalid GitHub installation"))
			return
		}
		q.Installation = id
	}
	if err := q.validate(); err != nil {
		agent.Fail(w, 400, err)
		return
	}
	c.resolveInstallation(r.Context(), &q)
	out, err := c.environmentNeeds(r.Context(), q.Repository, q.Branch, q.Directory, q.Installation)
	if err != nil {
		agent.Fail(w, 409, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	agent.JSON(w, 200, out.withSet(nil))
}

// repositoryRailsMasterKey tests the key typed in the wizard against the
// repository's encrypted credentials. The key arrives in the request body, is
// used once and is not stored or logged.
func (c *Control) repositoryRailsMasterKey(w http.ResponseWriter, r *http.Request) {
	var q needsQuery
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&q); err != nil {
		agent.Fail(w, 400, errors.New("invalid request"))
		return
	}
	if err := q.validate(); err != nil {
		agent.Fail(w, 400, err)
		return
	}
	c.resolveInstallation(r.Context(), &q)
	out, err := c.environmentNeeds(r.Context(), q.Repository, q.Branch, q.Directory, q.Installation)
	if err != nil {
		agent.Fail(w, 409, err)
		return
	}
	state := ""
	if out.Rails != nil {
		state = envscan.RailsMasterKeyState(out.credentials, q.Key)
	}
	w.Header().Set("Cache-Control", "no-store")
	agent.JSON(w, 200, map[string]string{"state": state})
}

// appEnvironmentNeeds answers an application's Environment tab: what its
// source reads, which of it is set, and whether its saved Rails master key
// opens the committed credentials (the hosting agent tests that; the key
// never leaves its server).
func (c *Control) appEnvironmentNeeds(w http.ResponseWriter, r *http.Request) {
	a, ok := c.app(r.PathValue("id"))
	if !ok || a.Retiring {
		http.NotFound(w, r)
		return
	}
	if a.Repository == "" {
		agent.Fail(w, 409, errors.New("this application has no repository to read"))
		return
	}
	var settings agent.Settings
	settingsPath := "/v1/apps/" + a.ID + "/settings"
	if a.Native != nil {
		settingsPath = "/v1/native/apps/" + a.ID + "/settings"
	}
	if err := c.agentCall(r, a.ServerID, "GET", settingsPath, nil, &settings); err != nil {
		failAgent(w, err)
		return
	}
	branch := settings.Branch
	if branch == "" {
		branch = a.Branch
	}
	needs, err := c.environmentNeeds(r.Context(), a.Repository, branch, a.Build.SourceDirectory, a.GitHubInstallation)
	if err != nil {
		agent.Fail(w, 409, err)
		return
	}
	out := needs.withSet(settings.EnvKeys)
	if out.Rails != nil && a.Native != nil {
		var reply struct {
			State string `json:"state"`
		}
		// An agent without the check leaves the state empty: nothing is claimed.
		if err := c.agentCall(r, a.ServerID, "POST", "/v1/native/apps/"+url.PathEscape(a.ID)+"/rails-master-key/check", map[string]string{"encrypted": string(needs.credentials)}, &reply); err == nil {
			out.Rails.State = reply.State
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	agent.JSON(w, 200, out)
}
