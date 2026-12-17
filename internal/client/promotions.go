package client

import (
	"net/url"
	"slices"
)

type PromotionPreview struct {
	SourceEnvID string           `json:"source_env_id"`
	TargetEnvID string           `json:"target_env_id"`
	Summary     PromotionSummary `json:"summary"`
	Entries     []PromotionEntry `json:"entries"`
	ApplyURL    string           `json:"apply_url,omitempty"`
}

type PromotionSummary struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Extra   int `json:"extra"`
}

type PromotionEntry struct {
	Key     string                  `json:"key"`
	Locales []PromotionLocaleChange `json:"locales"`
}

type PromotionLocaleChange struct {
	Locale      string  `json:"locale"`
	ChangeType  string  `json:"change_type"`
	SourceValue *string `json:"source_value"`
	TargetValue *string `json:"target_value"`
}

func (c *Client) PromotionPreview(sourceEnvID, targetEnvID string) (*PromotionPreview, error) {
	q := url.Values{}
	q.Set("source_env_id", sourceEnvID)
	q.Set("target_env_id", targetEnvID)

	var resp PromotionPreview
	err := c.do("GET", c.projectPath()+"/promotions/preview", q, nil, &resp)
	return &resp, err
}

func (p *PromotionPreview) KeepKeys(keys []string) (missing []string) {
	var entries []PromotionEntry
	var sum PromotionSummary
	for _, e := range p.Entries {
		if !slices.Contains(keys, e.Key) {
			continue
		}
		promotable := false
		for _, l := range e.Locales {
			switch l.ChangeType {
			case "added":
				sum.Added++
				promotable = true
			case "updated":
				sum.Updated++
				promotable = true
			case "extra":
				sum.Extra++
			}
		}
		if promotable {
			entries = append(entries, e)
		}
	}
	for _, k := range keys {
		if !slices.ContainsFunc(entries, func(e PromotionEntry) bool { return e.Key == k }) {
			missing = append(missing, k)
		}
	}
	p.Entries, p.Summary = entries, sum
	return missing
}

type PromoteRequest struct {
	SourceEnvID string   `json:"source_env_id"`
	TargetEnvID string   `json:"target_env_id"`
	Keys        []string `json:"keys,omitempty"`
	PromoteAll  bool     `json:"promote_all,omitempty"`
}

type PromoteResponse struct {
	ReleaseID      string                `json:"release_id,omitempty"`
	KeysPromoted   int                   `json:"keys_promoted"`
	PublishResults []LocalePublishStatus `json:"publish_results"`
}

// Promote copies the given keys from source to target and republishes target bundles.
func (c *Client) Promote(req PromoteRequest) (*PromoteResponse, error) {
	var resp PromoteResponse
	err := c.do("POST", c.projectPath()+"/promotions", nil, req, &resp)
	return &resp, err
}
