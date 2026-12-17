package client

import (
	"net/url"
	"regexp"
	"strconv"
)

var releaseIDPattern = regexp.MustCompile(`^rel_[a-z0-9]{12,32}$`)

func ValidReleaseID(id string) bool { return releaseIDPattern.MatchString(id) }

type Release struct {
	ID                       string          `json:"id"`
	EnvID                    string          `json:"env_id"`
	Trigger                  string          `json:"trigger"`
	RestoredReleaseID        string          `json:"restored_release_id,omitempty"`
	RestoredReleaseCreatedAt string          `json:"restored_release_created_at,omitempty"`
	Actor                    *ReleaseActor   `json:"actor,omitempty"`
	Locales                  []ReleaseLocale `json:"locales"`
	CreatedAt                string          `json:"created_at"`
}

type ReleaseActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type ReleaseLocale struct {
	Locale      string `json:"locale"`
	Revision    int    `json:"revision"`
	StringCount int    `json:"string_count"`
	Published   bool   `json:"published"`
}

type ReleaseList struct {
	Data       []Release      `json:"data"`
	Pagination PaginationMeta `json:"pagination"`
}

func (c *Client) ListReleases(cursor string, limit int) (*ReleaseList, error) {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var list ReleaseList
	err := c.do("GET", c.envPath()+"/releases", q, nil, &list)
	return &list, err
}

// ListReleasePage returns one page when limit or cursor is set, otherwise every release.
func (c *Client) ListReleasePage(cursor string, limit int) (*ReleaseList, error) {
	if cursor != "" || limit > 0 {
		return c.ListReleases(cursor, limit)
	}
	all := &ReleaseList{Data: []Release{}}
	for {
		list, err := c.ListReleases(cursor, 0)
		if err != nil {
			return nil, err
		}
		all.Data = append(all.Data, list.Data...)
		if !list.Pagination.HasMore || list.Pagination.NextCursor == "" {
			return all, nil
		}
		cursor = list.Pagination.NextCursor
	}
}

type RollbackPreview struct {
	ReleaseID            string                 `json:"release_id"`
	LiveReleaseID        string                 `json:"live_release_id"`
	UnpublishedEditCount int                    `json:"unpublished_edit_count"`
	UntouchedLocales     []string               `json:"untouched_locales"`
	FormatChanges        []RollbackFormatChange `json:"format_changes"`
	Entries              []RollbackEntry        `json:"entries"`
}

type RollbackFormatChange struct {
	Key           string `json:"key"`
	CurrentFormat string `json:"current_format"`
	ReleaseFormat string `json:"release_format"`
}

type RollbackEntry struct {
	Key     string                 `json:"key"`
	Locales []RollbackLocaleChange `json:"locales"`
}

type RollbackLocaleChange struct {
	Locale              string  `json:"locale"`
	ReleaseValue        *string `json:"release_value,omitempty"`
	LiveValue           *string `json:"live_value,omitempty"`
	CurrentValue        *string `json:"current_value,omitempty"`
	Shared              bool    `json:"shared"`
	DiscardsUnpublished bool    `json:"discards_unpublished"`
}

func (c *Client) RollbackPreview(releaseID string) (*RollbackPreview, error) {
	var resp RollbackPreview
	err := c.do("GET", c.envPath()+"/releases/"+url.PathEscape(releaseID)+"/rollback-preview", nil, nil, &resp)
	return &resp, err
}

type RollbackRequest struct {
	ExpectedLiveReleaseID        string `json:"expected_live_release_id"`
	ExpectedUnpublishedEditCount int    `json:"expected_unpublished_edit_count"`
	DiscardUnpublished           bool   `json:"discard_unpublished,omitempty"`
}

type RollbackResponse struct {
	ReleaseID         string                `json:"release_id,omitempty"`
	RestoredReleaseID string                `json:"restored_release_id"`
	UntouchedLocales  []string              `json:"untouched_locales"`
	PublishResults    []LocalePublishStatus `json:"publish_results"`
	RolledBackAt      string                `json:"rolled_back_at"`
}

// Rollback republishes an earlier release's content as a new release. A nil
// error does not mean every locale was published: check PublishResults.
func (c *Client) Rollback(releaseID string, req RollbackRequest) (*RollbackResponse, error) {
	var resp RollbackResponse
	err := c.do("POST", c.envPath()+"/releases/"+url.PathEscape(releaseID)+"/rollback", nil, req, &resp)
	return &resp, err
}
