package client

import "net/url"

type ChangedString struct {
	StringEntry
	Locales []string `json:"locales"`
}

type StringChanges struct {
	Data        []ChangedString `json:"data"`
	DeletedKeys []string        `json:"deleted_keys"`
	Pagination  PaginationMeta  `json:"pagination"`
}

// StringChanges returns one page of catalog changes after cursor (empty: from the start).
func (c *Client) StringChanges(cursor string, values bool) (*StringChanges, error) {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if !values {
		q.Set("values", "false")
	}
	var page StringChanges
	err := c.do("GET", c.envPath()+"/string-changes", q, nil, &page)
	return &page, err
}
