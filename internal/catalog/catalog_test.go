package catalog

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/symbionix-sl/airstrings-cli/internal/client"
)

type row struct {
	client.StringEntry
	created time.Time
	seq     int
}

type server struct {
	*httptest.Server
	t       *testing.T
	mu      sync.Mutex
	seq     int
	rows    map[string]row
	deleted map[string]int
	bundles map[string][]byte
	metas   []client.BundleStatus
	cursor  string
	key     ed25519.PrivateKey

	legacy    bool
	noLocales bool
	sentFull  int
	listCalls int
	cdnCalls  int
}

func newServer(t *testing.T) *server {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, key, _ := ed25519.GenerateKey(nil)
	s := &server{t: t, rows: map[string]row{}, deleted: map[string]int{}, bundles: map[string][]byte{}, key: key}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

func (s *server) client() *client.Client { return client.New("k", s.URL, "proj", "env") }

var epoch = time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)

func (s *server) put(key, format, section string, created time.Time, values map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	r := row{created: created, seq: s.seq}
	r.Key, r.Format, r.Values = key, format, values
	if section != "" {
		r.SectionID = &section
	}
	if old, ok := s.rows[key]; ok {
		r.created = old.created
	}
	s.rows[key] = r
	delete(s.deleted, key)
}

func (s *server) del(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	delete(s.rows, key)
	s.deleted[key] = s.seq
}

func (s *server) seed(n int) {
	for i := range n {
		sec := ""
		if i%3 == 0 {
			sec = "sec_home"
		}
		s.put(fmt.Sprintf("%c.key_%03d", "aBz"[i%3], i), "text", sec, epoch.Add(time.Duration(i/40)*time.Microsecond),
			map[string]string{"en": fmt.Sprint("en ", i), "de": fmt.Sprint("de ", i)})
	}
}

func (s *server) publish(shared map[string]map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursor = strconv.Itoa(s.seq)
	s.metas = nil
	for _, loc := range []string{"de", "en"} {
		strs := map[string]map[string]string{}
		for k, v := range shared[loc] {
			strs[k] = map[string]string{"format": "text", "value": v}
		}
		for k, r := range s.rows {
			if v, ok := r.Values[loc]; ok {
				strs[k] = map[string]string{"format": r.Format, "value": v}
			}
		}
		body, _ := json.Marshal(strs)
		pub := base64.StdEncoding.EncodeToString(s.key.Public().(ed25519.PublicKey))
		head := fmt.Sprintf(`"format_version":1,"project_id":"proj","locale":%q,"revision":1,"created_at":"x"`, loc)
		sig := ed25519.Sign(s.key, fmt.Appendf(nil, `{%s,"strings":%s}`, head, body))
		s.bundles["/cdn/"+loc] = fmt.Appendf(nil, `{%s,"strings":%s,"key_id":%q,"signature":%q}`, head, body, pub, base64.RawURLEncoding.EncodeToString(sig))
		s.metas = append(s.metas, client.BundleStatus{ProjectID: "proj", Locale: loc, Revision: 1, KeyID: pub, CDNURL: s.URL + "/cdn/" + loc})
	}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	path := strings.TrimPrefix(r.URL.Path, "/v1/projects/proj/environments/env")
	switch {
	case strings.HasPrefix(path, "/cdn/"):
		s.cdnCalls++
		w.Write(s.bundles[path])
	case path == "/bundles":
		json.NewEncoder(w).Encode(map[string]any{"data": s.metas, "strings_cursor": s.cursor})
	case path == "/strings":
		s.listCalls++
		s.list(w, q.Get("cursor"), q.Get("locale"), q.Get("section"), q.Get("limit"))
	case path == "/string-changes" && !s.legacy:
		s.changes(w, q.Get("cursor"), q.Get("values") != "false")
	default:
		http.Error(w, `{"error":{"message":"not found"}}`, 404)
	}
}

func (s *server) list(w http.ResponseWriter, cursor, locale, section, limitArg string) {
	rows := []row{}
	for _, r := range s.rows {
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b row) int {
		return cmp.Or(b.created.Compare(a.created), strings.Compare(b.Key, a.Key))
	})
	limit, _ := strconv.Atoi(limitArg)
	if limit < 1 {
		limit = 50
	}
	limit = min(limit, 100)
	data, page := []client.StringEntry{}, client.PaginationMeta{}
	var last row
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	at, key, found := strings.Cut(string(raw), "|")
	after, perr := time.Parse(time.RFC3339Nano, at)
	if cursor != "" && (err != nil || !found || perr != nil) {
		http.Error(w, `{"error":{"message":"Invalid cursor"}}`, 400)
		return
	}
	for _, r := range rows {
		if cursor != "" && (r.created.After(after) || (r.created.Equal(after) && r.Key >= key)) {
			continue
		}
		if _, ok := r.Values[locale]; locale != "" && !ok {
			continue
		}
		if section != "" && (r.SectionID == nil || *r.SectionID != section) {
			continue
		}
		if len(data) == limit {
			page.HasMore = true
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.created.Format(time.RFC3339Nano) + "|" + last.Key))
			break
		}
		last = r
		r.CreatedAt = r.created.Format(time.RFC3339)
		r.UpdatedAt = r.CreatedAt
		data = append(data, r.StringEntry)
	}
	json.NewEncoder(w).Encode(client.StringList{Data: data, Pagination: page})
}

func (s *server) changes(w http.ResponseWriter, cursor string, values bool) {
	from, err := strconv.Atoi(cmp.Or(cursor, "0"))
	if err != nil || from > s.seq {
		http.Error(w, `{"error":{"message":"bad cursor"}}`, 400)
		return
	}
	bySeq := map[int]string{}
	for k, r := range s.rows {
		bySeq[r.seq] = k
	}
	for k, n := range s.deleted {
		bySeq[n] = k
	}
	data, gone, next, more := []map[string]any{}, []string{}, from, false
	for n := from + 1; n <= s.seq; n++ {
		if len(data)+len(gone) == 7 {
			more = true
			break
		}
		next = n
		k, ok := bySeq[n]
		if !ok {
			continue
		}
		r, live := s.rows[k]
		if !live {
			gone = append(gone, k)
			continue
		}
		at := r.created.Format(time.RFC3339Nano)
		e := map[string]any{"key": k, "format": r.Format, "section_id": r.SectionID, "created_at": at, "updated_at": at}
		if values {
			s.sentFull++
			e["values"] = r.Values
		} else if !s.noLocales {
			locales := []string{}
			for l := range r.Values {
				locales = append(locales, l)
			}
			slices.Sort(locales)
			e["locales"] = locales
		}
		data = append(data, e)
	}
	json.NewEncoder(w).Encode(map[string]any{"data": data, "deleted_keys": gone,
		"pagination": map[string]any{"has_more": more, "next_cursor": strconv.Itoa(next)}})
}

func (s *server) checkParity() {
	s.t.Helper()
	c := s.client()
	for _, opts := range []client.ListStringsOpts{{}, {Locale: "de"}, {Section: "sec_home"}, {Locale: "xx"}, {Locale: "en", Section: "sec_home"}} {
		want, err := c.ListAllStrings(opts)
		if err != nil {
			s.t.Fatal(err)
		}
		got, err := List(c, opts)
		if err != nil {
			s.t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Data, want) {
			s.t.Fatalf("%+v: cache differs from listing\n got %v\nwant %v", opts, got.Data, want)
		}
		for _, limit := range []int{0, 7, 33, 500} {
			page := opts
			page.Limit = limit
			if limit == 0 {
				page.Cursor = base64.RawURLEncoding.EncodeToString([]byte("2099-01-01T00:00:00Z|z"))
			}
			for {
				want, err := c.ListStrings(page)
				if err != nil {
					s.t.Fatal(err)
				}
				got, err := List(c, page)
				if err != nil {
					s.t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					s.t.Fatalf("%+v: page differs from listing\n got %+v\nwant %+v", page, got, want)
				}
				if !want.Pagination.HasMore {
					break
				}
				page.Cursor = want.Pagination.NextCursor
			}
		}
	}
}

func (s *server) mustList() *client.StringList {
	s.t.Helper()
	list, err := List(s.client(), client.ListStringsOpts{})
	if err != nil {
		s.t.Fatal(err)
	}
	return list
}

func TestListMatchesListingAcrossChanges(t *testing.T) {
	s := newServer(t)
	s.checkParity()
	s.seed(130)
	s.checkParity()

	steps := map[string]func(){
		"edit":           func() { s.put("a.key_000", "text", "sec_home", epoch, map[string]string{"en": "new", "de": "neu"}) },
		"delete":         func() { s.del("B.key_001") },
		"locale removal": func() { s.put("z.key_002", "text", "", epoch, map[string]string{"en": "en 2"}) },
		"section move":   func() { s.put("a.key_003", "text", "sec_other", epoch, map[string]string{"en": "en 3", "de": "de 3"}) },
		"format change":  func() { s.put("B.key_004", "icu", "", epoch, map[string]string{"en": "{n}", "de": "{n}"}) },
		"new key":        func() { s.put("new", "text", "", epoch.Add(time.Hour), map[string]string{"en": "n"}) },
		"re-create":      func() { s.put("B.key_001", "text", "", epoch.Add(2*time.Hour), map[string]string{"en": "again"}) },
		"unknown delete": func() { s.del("never.seen") },
	}
	for _, name := range []string{"edit", "delete", "locale removal", "section move", "format change", "new key", "re-create", "unknown delete"} {
		s.sentFull = 0
		steps[name]()
		s.checkParity()
		if s.sentFull > 1 {
			t.Errorf("%s: %d entries downloaded, want at most 1", name, s.sentFull)
		}
	}

	s.sentFull, s.listCalls = 0, 0
	s.mustList()
	if s.sentFull != 0 || s.listCalls != 0 {
		t.Errorf("nothing changed: %d entries and %d listing calls, want 0", s.sentFull, s.listCalls)
	}
}

func TestFirstDownloadUsesBundles(t *testing.T) {
	s := newServer(t)
	s.seed(60)
	s.put("ok", "text", "", epoch, map[string]string{"en": "OK"})
	s.publish(map[string]map[string]string{"de": {"ok": "shared", "shared.only": "x"}})
	s.put("a.key_000", "text", "", epoch, map[string]string{"en": "draft"})
	s.del("B.key_001")

	s.mustList()
	if s.cdnCalls != 2 || s.sentFull != 1 {
		t.Errorf("cdn calls %d, full entries %d; want 2 and 1", s.cdnCalls, s.sentFull)
	}
	s.checkParity()
}

func TestFirstDownloadFallsBackToAPI(t *testing.T) {
	for name, breakIt := range map[string]func(*server){
		"no cursor":        func(s *server) { s.cursor = "" },
		"no locales field": func(s *server) { s.noLocales = true },
		"tampered bundle": func(s *server) {
			s.bundles["/cdn/de"] = []byte(strings.Replace(string(s.bundles["/cdn/de"]), "de 0", "xx 0", 1))
		},
		"other key": func(s *server) { s.metas[0].KeyID = "other" },
		"missing text": func(s *server) {
			r := s.rows["a.key_000"]
			r.Values = map[string]string{"en": "en 0", "fr": "fr 0"}
			s.rows["a.key_000"] = r
		},
		"cursor ahead": func(s *server) { s.cursor = "9999" },
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			s.seed(20)
			s.publish(nil)
			breakIt(s)
			s.mustList()
			if s.sentFull < 20 {
				t.Errorf("%d full entries, want a full walk", s.sentFull)
			}
			s.checkParity()
		})
	}
}

func TestRejectedCursorRestarts(t *testing.T) {
	s := newServer(t)
	s.seed(20)
	s.mustList()
	s.rows, s.seq = map[string]row{}, 0
	s.seed(5)
	s.checkParity()
}

func TestOlderServerUsesListing(t *testing.T) {
	s := newServer(t)
	s.legacy = true
	s.seed(70)
	s.checkParity()
}

func TestSmallFirstPageSkipsDownload(t *testing.T) {
	s := newServer(t)
	s.seed(70)
	if _, err := List(s.client(), client.ListStringsOpts{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	if s.sentFull != 0 || s.listCalls != 1 {
		t.Errorf("full entries %d, listing calls %d; want 0 and 1", s.sentFull, s.listCalls)
	}
}

func TestInvalidCursorReportsServerError(t *testing.T) {
	s := newServer(t)
	if _, err := List(s.client(), client.ListStringsOpts{Cursor: "!!"}); !isStatus(err, 400) {
		t.Errorf("err = %v, want API error 400", err)
	}
}

func TestCacheFile(t *testing.T) {
	s := newServer(t)
	s.seed(40)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := List(s.client(), client.ListStringsOpts{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s.checkParity()

	path := cachePath(s.client())
	for p, want := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want mode %o", p, info.Mode(), err, want)
		}
	}
	if files, _ := os.ReadDir(filepath.Dir(path)); len(files) != 1 {
		t.Errorf("%d files in cache dir, want 1", len(files))
	}
	if cachePath(client.New("k", s.URL, "proj", "env2")) == path || cachePath(client.New("k", "https://x.test", "proj", "env")) == path {
		t.Error("cache path is shared between environments or hosts")
	}

	os.WriteFile(path, []byte(`{"version":1,"entr`), 0600)
	s.checkParity()
}
