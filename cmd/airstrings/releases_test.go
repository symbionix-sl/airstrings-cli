package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const (
	relTarget = "rel_aaaaaaaaaaaa"
	relLive   = "rel_bbbbbbbbbbbb"
	relNew    = "rel_cccccccccccc"
)

const rollbackPreviewBody = `{"release_id":"rel_aaaaaaaaaaaa","live_release_id":"rel_bbbbbbbbbbbb","unpublished_edit_count":1,` +
	`"untouched_locales":["fr"],"format_changes":[{"key":"cart.count","current_format":"icu","release_format":"text"}],"entries":[` +
	`{"key":"cart.count","locales":[{"locale":"en","release_value":"a","live_value":"b","current_value":"c","shared":false,"discards_unpublished":true}]},` +
	`{"key":"new.key","locales":[{"locale":"en","live_value":"b","current_value":"b","shared":false,"discards_unpublished":false}]},` +
	`{"key":"brand","locales":[{"locale":"en","release_value":"a","live_value":"b","current_value":"b","shared":true,"discards_unpublished":false}]}]}`

func rollbackServer(t *testing.T, env string, post func(w http.ResponseWriter, body string)) string {
	base := "/v1/projects/proj_test/environments/" + env + "/releases/" + relTarget
	srv := guidanceServer(t, true, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method + " " + r.URL.Path {
		case "GET " + base + "/rollback-preview":
			w.Write([]byte(rollbackPreviewBody))
		case "POST " + base + "/rollback":
			b, _ := io.ReadAll(r.Body)
			post(w, string(b))
		default:
			return false
		}
		return true
	})
	return stagingWorkspace(t, srv.URL)
}

func rollbackOK(results string) string {
	return `{"release_id":"` + relNew + `","restored_release_id":"` + relTarget + `","untouched_locales":["fr"],"publish_results":` + results + `,"rolled_back_at":"2026-12-17T00:00:00Z"}`
}

func wantAll(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s missing %q:\n%s", what, w, got)
		}
	}
}

func TestReleasesListsAllPagesAndMarksLive(t *testing.T) {
	var queries []string
	srv := guidanceServer(t, true, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/projects/proj_test/environments/env_prod/releases" {
			return false
		}
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("cursor") == "" {
			w.Write([]byte(`{"data":[{"id":"` + relLive + `","env_id":"env_prod","trigger":"rollback","restored_release_id":"` + relTarget + `","restored_release_created_at":"2026-12-16T00:00:00Z","actor":{"type":"user","id":"usr_1"},` +
				`"locales":[{"locale":"en","revision":3,"string_count":2,"published":true},{"locale":"it","revision":1,"string_count":2,"published":false}],"created_at":"2026-12-17T00:00:00Z"}],` +
				`"pagination":{"has_more":true,"next_cursor":"c2"}}`))
		} else {
			w.Write([]byte(`{"data":[{"id":"` + relTarget + `","env_id":"env_prod","trigger":"baseline","locales":[],"created_at":"2026-12-16T00:00:00Z"}],"pagination":{"has_more":false}}`))
		}
		return true
	})
	dir := stagingWorkspace(t, srv.URL)

	code, stdout, stderr := runSharedInDir(t, dir, nil, "releases", "--env", "production")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	wantAll(t, "stdout", stdout, relLive+"  live", "rollback of "+relTarget+" (2026-12-16T00:00:00Z)", "usr_1", "1 of 2 (en)", "baseline")
	if strings.Count(stdout, " live ") != 1 {
		t.Errorf("want one live release:\n%s", stdout)
	}

	queries = nil
	_, stdout, _ = runSharedInDir(t, dir, nil, "releases", "--env", "production", "--limit", "1", "--json")
	var page struct {
		Data       []struct{ ID string }
		Pagination struct {
			NextCursor string `json:"next_cursor"`
		}
	}
	if err := json.Unmarshal([]byte(stdout), &page); err != nil || len(page.Data) != 1 || page.Pagination.NextCursor != "c2" {
		t.Errorf("err = %v, page = %+v", err, page)
	}
	if len(queries) != 1 || queries[0] != "limit=1" {
		t.Errorf("queries = %v", queries)
	}

	_, stdout, _ = runSharedInDir(t, dir, nil, "releases", "--env", "production", "--cursor", "c2")
	if strings.Contains(stdout, "live") {
		t.Errorf("later page marked live:\n%s", stdout)
	}
}

func TestRollbackDryRunChangesNothing(t *testing.T) {
	dir := rollbackServer(t, "env_prod", func(w http.ResponseWriter, b string) { t.Errorf("dry run posted %s", b) })
	code, stdout, stderr := runSharedInDir(t, dir, nil, "rollback", relTarget, "--env", "production", "--dry-run")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	apply := "airstrings rollback " + relTarget + " --env production --expect-live " + relLive + " --discard-unpublished=1"
	wantAll(t, "stdout", stdout, "removed", "loses unpublished edit",
		"Format changes in every environment: cart.count (icu → text)",
		"stay live, not rolled back: fr", "current value: brand",
		"Rollback would overwrite 1 unpublished edit. Add `--discard-unpublished` to drop them.", "Apply: "+apply)

	_, stdout, _ = runSharedInDir(t, dir, nil, "rollback", relTarget, "--env", "production", "--dry-run", "--json")
	var plan map[string]any
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil || plan["live_release_id"] != relLive || plan["apply_command"] != apply {
		t.Errorf("err = %v, plan = %v", err, plan)
	}
}

func TestRollbackDryRunWithoutEditsPrintsNoDiscard(t *testing.T) {
	srv := guidanceServer(t, true, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/rollback-preview") {
			return false
		}
		w.Write([]byte(strings.Replace(rollbackPreviewBody, `"unpublished_edit_count":1`, `"unpublished_edit_count":0`, 1)))
		return true
	})
	code, stdout, stderr := runSharedInDir(t, stagingWorkspace(t, srv.URL), nil, "rollback", relTarget, "--dry-run")
	if code != 0 || strings.Contains(stdout, "--discard-unpublished") {
		t.Errorf("exit = %d\n%s%s", code, stdout, stderr)
	}
}

func TestRollbackRequestBody(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, `{"expected_live_release_id":"` + relLive + `","expected_unpublished_edit_count":1}`},
		{[]string{"--expect-live", relNew}, `{"expected_live_release_id":"` + relNew + `","expected_unpublished_edit_count":1}`},
		{[]string{"--discard-unpublished=3"}, `{"expected_live_release_id":"` + relLive + `","expected_unpublished_edit_count":3,"discard_unpublished":true}`},
		{[]string{"--discard-unpublished=0"}, `{"expected_live_release_id":"` + relLive + `","expected_unpublished_edit_count":0,"discard_unpublished":true}`},
		{[]string{"--discard-unpublished"}, `{"expected_live_release_id":"` + relLive + `","expected_unpublished_edit_count":1,"discard_unpublished":true}`},
	} {
		var body string
		dir := rollbackServer(t, "env_prod", func(w http.ResponseWriter, b string) {
			body = b
			w.Write([]byte(rollbackOK(`[{"locale":"en","status":"ok"}]`)))
		})
		code, stdout, stderr := runSharedInDir(t, dir, nil, append([]string{"rollback", relTarget, "--env", "production"}, tt.args...)...)
		if code != 0 || body != tt.want {
			t.Errorf("%v: exit = %d, body = %s\n%s", tt.args, code, body, stderr)
		}
		wantAll(t, "stdout", stdout, "Rolled back production to "+relTarget+" as release "+relNew)
		wantAll(t, "stderr", stderr, "Fix staging before the next promotion, or the same content returns.")
	}
}

func TestRollbackStagingSkipsFixStagingWarning(t *testing.T) {
	dir := rollbackServer(t, "env_staging", func(w http.ResponseWriter, b string) {
		w.Write([]byte(rollbackOK(`[{"locale":"en","status":"ok"}]`)))
	})
	code, stdout, stderr := runSharedInDir(t, dir, nil, "rollback", relTarget)
	if code != 0 || strings.Contains(stdout+stderr, "Fix staging") {
		t.Errorf("exit = %d\n%s%s", code, stdout, stderr)
	}
}

func TestRollbackPublishFailureExits1(t *testing.T) {
	dir := rollbackServer(t, "env_prod", func(w http.ResponseWriter, b string) {
		w.Write([]byte(rollbackOK(`[{"locale":"en","status":"ok"},{"locale":"it","status":"error","error":"r2 down"}]`)))
	})
	for _, extra := range [][]string{nil, {"--json"}, {"--discard-unpublished=1"}} {
		code, stdout, stderr := runSharedInDir(t, dir, nil, append([]string{"rollback", relTarget, "--env", "production"}, extra...)...)
		if code != 1 {
			t.Errorf("%v: exit = %d", extra, code)
		}
		wantAll(t, "stdout", stdout, "r2 down")
		wantAll(t, "stderr", stderr, "1 of 2 locales failed to publish: it", "airstrings rollback "+relTarget+" --env production --expect-live "+relNew)
		if strings.Contains(stderr, "--discard-unpublished") {
			t.Errorf("retry must not discard edits:\n%s", stderr)
		}
		if strings.Contains(stdout, "Rolled back production") {
			t.Errorf("claimed success:\n%s", stdout)
		}
	}
}

func TestRollbackErrors(t *testing.T) {
	conflict := func(field, next string) string {
		return fmt.Sprintf(`{"error":{"code":"conflict","message":"refused"%s,"details":[{"field":%q,"reason":"r"}]}}`, next, field)
	}
	for _, tt := range []struct {
		name, env, body string
		status, code    int
		want            string
	}{
		{"stale preview", "production", conflict("expected_live_release_id", ""), 409, 1, "Next step: Preview again: `airstrings rollback " + relTarget + " --env production --dry-run`"},
		{"edits changed", "production", conflict("expected_unpublished_edit_count", ""), 409, 1, "Next step: Preview again: `airstrings rollback " + relTarget + " --env production --dry-run`"},
		{"unpublished protected", "production", conflict("discard_unpublished", ""), 409, 1, "Next step: Add `--discard-unpublished` to drop them"},
		{"unpublished open", "staging", conflict("discard_unpublished", ""), 409, 1, "Next step: Publish them first, or add `--discard-unpublished`"},
		{"api next step wins", "staging", conflict("discard_unpublished", `,"next_step":"from api"`), 409, 1, "Next step: from api"},
		{"protected", "production", `{"error":{"code":"environment_protected","message":"Production is protected","next_step":"Ask a human"}}`, 403, 7, "Next step: Ask a human"},
	} {
		dir := rollbackServer(t, "env_"+map[string]string{"production": "prod", "staging": "staging"}[tt.env], func(w http.ResponseWriter, b string) {
			w.WriteHeader(tt.status)
			w.Write([]byte(tt.body))
		})
		code, _, stderr := runSharedInDir(t, dir, nil, "rollback", relTarget, "--env", tt.env)
		if code != tt.code || !strings.Contains(stderr, tt.want) {
			t.Errorf("%s: exit = %d, want %d\n%s", tt.name, code, tt.code, stderr)
		}
	}
}

func TestRollbackUsageErrors(t *testing.T) {
	dir := rollbackServer(t, "env_prod", func(w http.ResponseWriter, b string) { t.Errorf("posted %s", b) })
	for _, args := range [][]string{
		{"rollback"}, {"rollback", "rev42"}, {"rollback", "../strings/x"}, {"rollback", relTarget, relLive},
		{"rollback", relTarget, "--env"}, {"rollback", relTarget, "--force"}, {"rollback", relTarget, "--expect-live", "x"},
		{"rollback", relTarget, "--discard-unpublished="}, {"rollback", relTarget, "--discard-unpublished=x"}, {"rollback", relTarget, "--discard-unpublished=-1"},
		{"rollback", relTarget, "--env", "nope"}, {"releases", "--limit", "0"}, {"releases", "--limit", "x"}, {"releases", "extra"},
	} {
		if code, _, stderr := runSharedInDir(t, dir, nil, args...); code != 2 {
			t.Errorf("%v: exit = %d\n%s", args, code, stderr)
		}
	}
}

func TestPromoteLargeDiffMakesOneRelease(t *testing.T) {
	var entries, flags []string
	for i := range 501 {
		entries = append(entries, fmt.Sprintf(`{"key":"k%d","locales":[{"locale":"en","change_type":"updated"}]}`, i))
		flags = append(flags, "--key", fmt.Sprintf("k%d", i))
	}
	for _, tt := range []struct {
		args  []string
		calls int
		all   bool
	}{{nil, 1, true}, {flags, 2, false}} {
		var bodies []string
		dir := promoteServer(t, "["+strings.Join(entries, ",")+"]", func(w http.ResponseWriter, b string) {
			bodies = append(bodies, b)
			w.Write([]byte(`{"release_id":"` + relNew + `","keys_promoted":1,"publish_results":[]}`))
		})
		code, stdout, stderr := runSharedInDir(t, dir, nil, append([]string{"promote", "--to", "production"}, tt.args...)...)
		if code != 0 || len(bodies) != tt.calls {
			t.Fatalf("exit = %d, calls = %d, want %d\n%s", code, len(bodies), tt.calls, stderr)
		}
		if got := strings.HasSuffix(bodies[0], `"promote_all":true}`) && !strings.Contains(bodies[0], `"keys"`); got != tt.all {
			t.Errorf("promote_all = %v, want %v: %.120s", got, tt.all, bodies[0])
		}
		wantAll(t, "stdout", stdout, "as release "+relNew)
	}
}

func TestPrintedCommandsKeepProjectFlag(t *testing.T) {
	const flag = " --env production --project proj_test"
	next := ""
	dir := rollbackServer(t, "env_prod", func(w http.ResponseWriter, b string) {
		if next == "" {
			w.Write([]byte(rollbackOK(`[{"locale":"en","status":"error","error":"r2 down"}]`)))
			return
		}
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"error":{"code":"conflict","message":"refused"%s,"details":[{"field":"expected_live_release_id","reason":"r"}]}}`, next)
	})
	args := []string{"rollback", relTarget, "--env", "production", "--project", "proj_test"}

	_, stdout, _ := runSharedInDir(t, dir, nil, append(args, "--dry-run")...)
	wantAll(t, "dry run", stdout, "Apply: airstrings rollback "+relTarget+flag+" --expect-live "+relLive)
	_, _, stderr := runSharedInDir(t, dir, nil, args...)
	wantAll(t, "retry", stderr, "airstrings rollback "+relTarget+flag+" --expect-live "+relNew)
	for _, next = range []string{" ", `,"next_step":"Preview again: ` + "`airstrings rollback " + relTarget + " --env production --dry-run`" + `"`} {
		_, _, stderr = runSharedInDir(t, dir, nil, args...)
		wantAll(t, "conflict", stderr, "Next step: Preview again: `airstrings rollback "+relTarget+flag+" --dry-run`")
	}
}
