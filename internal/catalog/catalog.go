// Package catalog lists an environment's strings from a per-user cache kept current through the string-changes API.
package catalog

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/symbionix-sl/airstrings-cli/internal/bundlepull"
	"github.com/symbionix-sl/airstrings-cli/internal/client"
	"github.com/symbionix-sl/airstrings-cli/internal/output"
	"github.com/symbionix-sl/airstrings-cli/internal/workspace"
)

const (
	cacheVersion = 1
	defaultLimit = 50
	maxLimit     = 100
)

type state struct {
	Version   int                           `json:"version"`
	BaseURL   string                        `json:"base_url"`
	ProjectID string                        `json:"project_id"`
	EnvID     string                        `json:"env_id"`
	Cursor    string                        `json:"cursor"`
	Entries   map[string]client.StringEntry `json:"entries"`
}

// List returns the strings matching opts in the order of the listing endpoint:
// one page when opts has a limit or cursor, everything otherwise.
func List(c *client.Client, opts client.ListStringsOpts) (*client.StringList, error) {
	bounded := opts.Limit > 0 || opts.Cursor != ""
	after, ok := parseCursor(opts.Cursor)
	if !ok {
		return c.ListStrings(opts)
	}

	st := load(c)
	if st.Cursor == "" && opts.Limit > 0 && opts.Cursor == "" {
		return c.ListStrings(opts)
	}
	if err := st.sync(c); isStatus(err, 404) {
		if bounded {
			return c.ListStrings(opts)
		}
		all, err := c.ListAllStrings(opts)
		return &client.StringList{Data: all}, err
	} else if err != nil {
		return nil, err
	}

	entries, err := st.sorted()
	if err != nil {
		return nil, err
	}
	list := &client.StringList{}
	if bounded {
		list.Data = []client.StringEntry{}
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	var last datedEntry
	for _, e := range entries {
		if _, has := e.Values[opts.Locale]; opts.Locale != "" && !has {
			continue
		}
		if opts.Section != "" && (e.SectionID == nil || *e.SectionID != opts.Section) {
			continue
		}
		if after != nil && compare(e, *after) <= 0 {
			continue
		}
		if bounded && len(list.Data) == limit {
			list.Pagination = client.PaginationMeta{HasMore: true, NextCursor: formatCursor(last)}
			break
		}
		last = e
		e.CreatedAt = wholeSeconds(e.CreatedAt)
		e.UpdatedAt = wholeSeconds(e.UpdatedAt)
		list.Data = append(list.Data, e.StringEntry)
	}
	return list, nil
}

type datedEntry struct {
	client.StringEntry
	created time.Time
}

func compare(a, b datedEntry) int {
	return cmp.Or(b.created.Compare(a.created), strings.Compare(b.Key, a.Key))
}

func (s *state) sorted() ([]datedEntry, error) {
	entries := make([]datedEntry, 0, len(s.Entries))
	for _, e := range s.Entries {
		created, err := time.Parse(time.RFC3339Nano, e.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("string %q: %w", e.Key, err)
		}
		entries = append(entries, datedEntry{e, created})
	}
	slices.SortFunc(entries, compare)
	return entries, nil
}

// Same encoding as the listing endpoint, so a paging loop survives a switch between cache and server.
func formatCursor(e datedEntry) string {
	return base64.RawURLEncoding.EncodeToString([]byte(e.CreatedAt + "|" + e.Key))
}

func parseCursor(cursor string) (*datedEntry, bool) {
	if cursor == "" {
		return nil, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, false
	}
	at, key, found := strings.Cut(string(raw), "|")
	created, err := time.Parse(time.RFC3339Nano, at)
	if !found || err != nil {
		return nil, false
	}
	return &datedEntry{client.StringEntry{Key: key}, created}, true
}

// The listing endpoint returns timestamps without fractional seconds.
func wholeSeconds(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ts
	}
	return t.UTC().Format(time.RFC3339)
}

func (s *state) sync(c *client.Client) error {
	if s.Cursor == "" {
		if err := s.fromBundles(c); err == nil {
			s.save(c)
			return nil
		}
		s.reset()
	}
	started := s.Cursor
	err := s.walk(c, true, s.apply)
	if started != "" && isStatus(err, 400) {
		s.reset()
		return s.sync(c)
	}
	if s.Cursor != started {
		s.save(c)
	}
	return err
}

func (s *state) reset() {
	s.Cursor, s.Entries = "", map[string]client.StringEntry{}
}

func (s *state) apply(page *client.StringChanges) {
	for _, e := range page.Data {
		s.Entries[e.Key] = e.StringEntry
	}
	for _, key := range page.DeletedKeys {
		delete(s.Entries, key)
	}
}

func (s *state) walk(c *client.Client, values bool, apply func(*client.StringChanges)) error {
	for {
		page, err := c.StringChanges(s.Cursor, values)
		if err != nil {
			return err
		}
		next := page.Pagination.NextCursor
		if next == "" || (page.Pagination.HasMore && next == s.Cursor) {
			return errors.New("string-changes returned no usable next_cursor")
		}
		apply(page)
		s.Cursor = next
		if !page.Pagination.HasMore {
			return nil
		}
	}
}

// fromBundles fills an empty state with published texts from the CDN plus the
// changes made since. On any error the caller walks the API instead.
func (s *state) fromBundles(c *client.Client) error {
	bundles, err := c.GetBundleList()
	if err != nil {
		return err
	}
	if bundles.StringsCursor == "" {
		return errors.New("no bundle cursor")
	}
	texts, err := bundlepull.FetchValues(bundles.Data)
	if err != nil {
		return err
	}

	expected := map[string][]string{}
	err = s.walk(c, false, func(page *client.StringChanges) {
		s.apply(page)
		for _, e := range page.Data {
			expected[e.Key] = e.Locales
		}
		for _, key := range page.DeletedKeys {
			delete(expected, key)
		}
	})
	if err != nil {
		return err
	}
	for key, locales := range expected {
		e := s.Entries[key]
		e.Values = make(map[string]string, len(locales))
		for _, locale := range locales {
			if v, ok := texts[locale][key]; ok {
				e.Values[locale] = v
			}
		}
		s.Entries[key] = e
	}

	s.Cursor = bundles.StringsCursor
	err = s.walk(c, true, func(page *client.StringChanges) {
		s.apply(page)
		for _, e := range page.Data {
			delete(expected, e.Key)
		}
		for _, key := range page.DeletedKeys {
			delete(expected, key)
		}
	})
	if err != nil {
		return err
	}
	for key, locales := range expected {
		if len(locales) == 0 || len(s.Entries[key].Values) != len(locales) {
			return fmt.Errorf("bundles do not cover %q", key)
		}
	}
	return nil
}

func cachePath(c *client.Client) string {
	id := strings.Join([]string{strings.TrimRight(c.BaseURL(), "/"), c.ProjectID(), c.EnvID()}, "\n")
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(id)))
	return filepath.Join(filepath.Dir(workspace.CredentialsPath()), "cache", name)
}

func load(c *client.Client) *state {
	var s state
	data, err := os.ReadFile(cachePath(c))
	if err != nil || json.Unmarshal(data, &s) != nil || s.Version != cacheVersion || s.Entries == nil ||
		s.ProjectID != c.ProjectID() || s.EnvID != c.EnvID() {
		s = state{Version: cacheVersion, BaseURL: c.BaseURL(), ProjectID: c.ProjectID(), EnvID: c.EnvID()}
		s.reset()
	}
	return &s
}

func (s *state) save(c *client.Client) {
	path := cachePath(c)
	data, err := json.Marshal(s)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0700)
	}
	if err == nil {
		err = workspace.WriteFileAtomic(path, data)
	}
	if err != nil {
		output.Warnf("could not save the strings cache, the next run downloads everything again: %s", err)
	}
}

func isStatus(err error, code int) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == code
}
