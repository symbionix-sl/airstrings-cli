package guide

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/symbionix-sl/airstrings-cli/internal/client"
)

// RollbackPlan is the rollback preview payload shared by CLI --json and MCP.
type RollbackPlan struct {
	*client.RollbackPreview
	Notes        []string `json:"notes,omitempty"`
	ApplyCommand string   `json:"apply_command"`
}

// RollbackResult is the rollback payload shared by CLI --json and MCP.
type RollbackResult struct {
	*client.RollbackResponse
	Notes  []string `json:"notes,omitempty"`
	Hint   *Hint    `json:"hint,omitempty"`
	Failed bool     `json:"-"`
}

func rollbackCommand(releaseID string, env client.Environment, project string) string {
	return fmt.Sprintf("airstrings rollback %s --env %s%s", releaseID, ShellArg(env.Name), ProjectArg(project))
}

// ProjectArg repeats a --project flag in a printed command; empty when it was not passed.
func ProjectArg(project string) string {
	if project == "" {
		return ""
	}
	return " --project " + ShellArg(project)
}

func PreviewRollback(c *client.Client, env client.Environment, releaseID, project string) (*RollbackPlan, error) {
	p, err := c.RollbackPreview(releaseID)
	if err != nil {
		return nil, err
	}
	notes := rollbackNotes(p)
	if n := p.UnpublishedEditCount; n > 0 {
		notes = append(notes, fmt.Sprintf("Rollback would overwrite %d unpublished %s. %s.", n, plural(n, "edit"), unpublishedNextStep(env)))
	}
	apply := rollbackCommand(releaseID, env, project) + " --expect-live " + p.LiveReleaseID
	if p.UnpublishedEditCount > 0 {
		apply += fmt.Sprintf(" --discard-unpublished=%d", p.UnpublishedEditCount)
	}
	return &RollbackPlan{p, notes, apply}, nil
}

// RollbackOptions carries what the user saw in the preview. Zero values mean the state right now.
type RollbackOptions struct {
	ExpectLive         string
	ExpectEdits        *int
	DiscardUnpublished bool
	Project            string
}

// Rollback rolls back only if the state in opts still holds.
func Rollback(c *client.Client, env client.Environment, releaseID string, opts RollbackOptions) (*RollbackResult, error) {
	p, err := c.RollbackPreview(releaseID)
	if err != nil {
		return nil, err
	}
	expectLive, expectEdits := opts.ExpectLive, p.UnpublishedEditCount
	if expectLive == "" {
		expectLive = p.LiveReleaseID
	}
	if opts.ExpectEdits != nil {
		expectEdits = *opts.ExpectEdits
	}
	resp, err := c.Rollback(releaseID, client.RollbackRequest{
		ExpectedLiveReleaseID:        expectLive,
		ExpectedUnpublishedEditCount: expectEdits,
		DiscardUnpublished:           opts.DiscardUnpublished,
	})
	if err != nil {
		return nil, rollbackError(err, env, releaseID, opts.Project)
	}
	res := &RollbackResult{RollbackResponse: resp, Notes: rollbackNotes(p)}
	var failed []string
	for _, r := range resp.PublishResults {
		if r.Status != "ok" {
			failed = append(failed, client.StripControl(r.Locale))
		}
	}
	switch {
	case len(failed) > 0:
		res.Failed = true
		live := resp.ReleaseID
		if live == "" {
			live = expectLive
		}
		res.Hint = &Hint{
			Message:  fmt.Sprintf("Values are restored in %s, but %d of %d locales failed to publish: %s.", client.StripControl(env.Name), len(failed), len(resp.PublishResults), strings.Join(failed, ", ")),
			NextStep: fmt.Sprintf("Run it again: `%s --expect-live %s`", rollbackCommand(releaseID, env, opts.Project), live),
		}
	case (env.IsDefault || env.IsSealed) && !strings.EqualFold(env.Name, "staging"):
		res.Hint = &Hint{
			Message:  fmt.Sprintf("Rolled back %s.", client.StripControl(env.Name)),
			NextStep: "Fix staging before the next promotion, or the same content returns.",
		}
	}
	return res, nil
}

func rollbackError(err error, env client.Environment, releaseID, project string) error {
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	command := rollbackCommand(releaseID, env, project)
	if next := apiErr.Body.Error.NextStep; next != "" || apiErr.StatusCode != 409 {
		apiErr.Body.Error.NextStep = strings.ReplaceAll(next, rollbackCommand(releaseID, env, ""), command)
		return err
	}
	for _, d := range apiErr.Body.Error.Details {
		switch d.Field {
		case "expected_live_release_id", "expected_unpublished_edit_count":
			apiErr.Body.Error.NextStep = fmt.Sprintf("Preview again: `%s --dry-run`", command)
		case "discard_unpublished":
			apiErr.Body.Error.NextStep = unpublishedNextStep(env)
		}
	}
	return err
}

func unpublishedNextStep(env client.Environment) string {
	if env.IsSealed {
		return "Add `--discard-unpublished` to drop them"
	}
	return "Publish them first, or add `--discard-unpublished`"
}

func rollbackNotes(p *client.RollbackPreview) []string {
	var notes []string
	if len(p.FormatChanges) > 0 {
		var keys []string
		for _, f := range p.FormatChanges {
			keys = append(keys, fmt.Sprintf("%s (%s → %s)", f.Key, f.CurrentFormat, f.ReleaseFormat))
		}
		notes = append(notes, "Format changes in every environment: "+list(keys))
	}
	if len(p.UntouchedLocales) > 0 {
		notes = append(notes, "Locales first published after this release stay live, not rolled back: "+list(p.UntouchedLocales))
	}
	var shared []string
	for _, e := range p.Entries {
		if slices.ContainsFunc(e.Locales, func(l client.RollbackLocaleChange) bool { return l.Shared }) {
			shared = append(shared, e.Key)
		}
	}
	if len(shared) > 0 {
		notes = append(notes, "Shared keys get their value from this release, but the next publish uses the shared bucket's current value: "+list(shared))
	}
	return notes
}

func list(items []string) string { return client.StripControl(strings.Join(items, ", ")) }

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
