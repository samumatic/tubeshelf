package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/samumatic/tubeshelf/internal/auth"
	"github.com/samumatic/tubeshelf/internal/db"
	"github.com/samumatic/tubeshelf/internal/fetch"
	"github.com/samumatic/tubeshelf/internal/yt"
)

const chanA = "UCaaaaaaaaaaaaaaaaaaaaaa"

type app struct {
	t   *testing.T
	db  *sql.DB
	url string
	c   *http.Client
	yt  *yt.Client
}

func newApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	client := yt.New()
	client.BaseURL = "http://127.0.0.1:1" // tests must never reach YouTube
	secret, _ := auth.LoadSecret(dir)
	s := &Server{DB: d, YT: client, Fetcher: fetch.New(d, client), Secret: secret, DataDir: dir, Version: "test"}
	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); d.Close() })
	jar, _ := cookiejar.New(nil)
	return &app{t: t, db: d, url: srv.URL, c: &http.Client{Jar: jar}, yt: client}
}

func (a *app) get(path string) (int, string) {
	a.t.Helper()
	res, err := a.c.Get(a.url + path)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// post submits a form the way app.js does and returns the status and body.
func (a *app) post(path string, form url.Values, headers ...string) (int, string) {
	a.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, a.url+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Requested-With", "fetch")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := a.c.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// cheapHash is "correct horse" hashed at the lowest cost: at the real cost every
// sign-in takes seconds under the race detector, and all tests start with one.
var cheapHash, _ = bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)

// signUp signs in as the admin of a server with one channel.
func (a *app) signUp() {
	a.t.Helper()
	u, err := auth.CreateUser(a.db, "admin@example.com", "", "", true)
	if err != nil {
		a.t.Fatal(err)
	}
	a.db.Exec(`UPDATE users SET source = 'setup', password_hash = ? WHERE id = ?`, string(cheapHash), u.ID)
	if code, _ := a.post("/login", url.Values{"email": {"admin@example.com"}, "password": {"correct horse"}}); code != http.StatusOK {
		a.t.Fatalf("sign-in: status %d", code)
	}
	a.seed()
}

// seed adds one channel with videos, followed by everyone.
func (a *app) seed() {
	now := time.Now().Unix()
	a.db.Exec(`INSERT INTO channels (id, title) VALUES (?, 'Chan A')`, chanA)
	a.db.Exec(`INSERT INTO subscriptions (user_id, channel_id, added_at) SELECT id, ?, 0 FROM users`, chanA)
	a.db.Exec(`INSERT INTO videos (id, channel_id, title, published_at, kind, duration_seconds) VALUES
		('video000001', ?, 'Regular <video>', ?, 'video', 600),
		('short000001', ?, 'A short one', ?, 'short', 30),
		('older000001', ?, 'Older video', ?, 'video', 100)`, chanA, now-60, chanA, now-120, chanA, now-180)
}

func TestSetupAndFeed(t *testing.T) {
	a := newApp(t)
	if _, body := a.get("/"); !strings.Contains(body, "This account becomes the administrator") {
		t.Fatal("fresh instance does not lead to setup")
	}
	if code, _ := a.post("/setup", url.Values{"email": {"admin@example.com"}, "password": {"correct horse"}}); code != http.StatusOK {
		t.Fatalf("setup: status %d", code)
	}
	a.seed()
	if code, _ := a.get("/setup"); code != http.StatusOK {
		t.Errorf("setup after setup: status %d", code)
	}
	if _, body := a.get("/setup"); strings.Contains(body, "This account becomes the administrator") {
		t.Error("setup is still reachable once a user exists")
	}

	_, body := a.get("/")
	if !strings.Contains(body, "Regular &lt;video&gt;") {
		t.Error("feed misses the video, or the title is not escaped")
	}
	if strings.Contains(body, "A short one") {
		t.Error("Shorts are shown although hide_shorts defaults to on")
	}
	if strings.Index(body, "Regular") > strings.Index(body, "Older video") {
		t.Error("feed is not newest first")
	}

	// Showing Shorts and searching.
	a.post("/account/preferences", url.Values{"hide_shorts": {"0"}})
	if _, body := a.get("/"); !strings.Contains(body, "A short one") {
		t.Error("Shorts still hidden after turning the filter off")
	}
	if _, body := a.get("/?q=older"); strings.Contains(body, "Regular") || !strings.Contains(body, "Older video") {
		t.Error("search does not filter by title")
	}
	if _, body := a.get("/?q=100%25"); strings.Contains(body, "Older video") {
		t.Error("% in a search acts as a wildcard")
	}
}

func TestWatchedLaterAndProgress(t *testing.T) {
	a := newApp(t)
	a.signUp()
	count := func(q string) (n int) { a.db.QueryRow(q).Scan(&n); return }

	if code, _ := a.post("/videos/video000001/later", url.Values{"on": {"1"}}); code != http.StatusNoContent {
		t.Fatalf("later: status %d", code)
	}
	if _, body := a.get("/later"); !strings.Contains(body, "Regular") {
		t.Error("saved video missing from Later")
	}

	// 50% does not count as watched at the default 90% threshold, 95% does.
	_, body := a.post("/videos/video000001/progress", url.Values{"t": {"300"}, "d": {"600"}})
	if !strings.Contains(body, `"watched":false`) {
		t.Errorf("progress 50%%: %s", body)
	}
	_, body = a.post("/videos/video000001/progress", url.Values{"t": {"570"}, "d": {"600"}})
	if !strings.Contains(body, `"watched":true`) {
		t.Errorf("progress 95%%: %s", body)
	}
	// Rewinding must not unmark it.
	a.post("/videos/video000001/progress", url.Values{"t": {"10"}, "d": {"600"}})
	if count(`SELECT watched FROM watch_state WHERE video_id = 'video000001'`) != 1 {
		t.Error("rewinding cleared the watched mark")
	}

	a.post("/account/preferences", url.Values{"hide_watched": {"1"}})
	if _, body := a.get("/"); strings.Contains(body, "Regular") {
		t.Error("watched video shown although hide_watched is on")
	}
	a.post("/videos/video000001/watched", url.Values{"on": {"0"}})
	if count(`SELECT watched + progress FROM watch_state WHERE video_id = 'video000001'`) != 0 {
		t.Error("unmarking did not clear watched and progress")
	}
	if code, _ := a.post("/videos/not-an-id!/watched", url.Values{"on": {"1"}}); code != http.StatusNotFound {
		t.Errorf("invalid video id: status %d", code)
	}
}

func TestAccessControl(t *testing.T) {
	a := newApp(t)
	a.signUp()
	auth.CreateUser(a.db, "user@example.com", "", "correct horse", false)

	// A cross-site POST carrying the session cookie is refused (CSRF).
	if code, _ := a.post("/videos/video000001/watched", url.Values{"on": {"1"}}, "Sec-Fetch-Site", "cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site POST: status %d, want 403", code)
	}

	anon := &app{t: t, db: a.db, url: a.url, c: &http.Client{}}
	if code, _ := anon.post("/videos/video000001/watched", url.Values{"on": {"1"}}); code != http.StatusUnauthorized {
		t.Errorf("anonymous POST: status %d, want 401", code)
	}
	if _, body := anon.get("/admin"); !strings.Contains(body, "Sign in") {
		t.Error("anonymous /admin does not lead to the login page")
	}

	jar, _ := cookiejar.New(nil)
	user := &app{t: t, db: a.db, url: a.url, c: &http.Client{Jar: jar}}
	if code, _ := user.post("/login", url.Values{"email": {"user@example.com"}, "password": {"correct horse"}}); code != http.StatusOK {
		t.Fatalf("login: status %d", code)
	}
	for _, p := range []string{"/admin", "/admin/users", "/settings/sign-in", "/settings/fetching", "/settings/defaults", "/settings/branding", "/admin/instance"} {
		if code, _ := user.get(p); code != http.StatusForbidden {
			t.Errorf("non-admin %s: status %d, want 403", p, code)
		}
	}
	if code, _ := user.upload("/admin/appearance", map[string]string{"app_name": "x", "layout": "plain", "radius": "1"}, nil); code != http.StatusForbidden {
		t.Errorf("non-admin POST /admin/appearance: status %d, want 403", code)
	}
	if code, _ := user.post("/admin/settings", url.Values{"retention_days": {"7"}}); code != http.StatusForbidden {
		t.Errorf("non-admin POST /admin/settings: status %d, want 403", code)
	}
	// Another user's feed stays empty: subscriptions are per user.
	if _, body := user.get("/"); strings.Contains(body, "Regular") {
		t.Error("user sees videos of a channel only the admin subscribed to")
	}
}

func TestAPIKey(t *testing.T) {
	a := newApp(t)
	a.signUp()
	var uid string
	a.db.QueryRow(`SELECT id FROM users`).Scan(&uid)
	key, _ := auth.NewAPIKey(a.db, uid, "script")

	call := func(key string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, a.url+"/api/subscriptions", nil)
		req.Header.Set("X-API-Key", key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	if code, body := call(key); code != http.StatusOK || !strings.Contains(body, chanA) {
		t.Errorf("valid key: %d %s", code, body)
	}
	if code, _ := call("tsk_nope"); code != http.StatusUnauthorized {
		t.Errorf("invalid key: status %d", code)
	}
	// A key does not open the HTML pages.
	req, _ := http.NewRequest(http.MethodGet, a.url+"/settings/profile", nil)
	req.Header.Set("X-API-Key", key)
	res, _ := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if res.StatusCode != http.StatusSeeOther {
		t.Errorf("API key on /settings/profile: status %d, want redirect to login", res.StatusCode)
	}
}

func TestParseImport(t *testing.T) {
	opmlFile := `<?xml version="1.0"?><opml version="2.0"><body>
		<outline text="YouTube Subscriptions"><outline text="Chan A" xmlUrl="https://www.youtube.com/feeds/videos.xml?channel_id=UCaaaaaaaaaaaaaaaaaaaaaa"/></outline>
		<outline text="Tech"><outline title="Chan B" xmlUrl="https://www.youtube.com/feeds/videos.xml?channel_id=UCbbbbbbbbbbbbbbbbbbbbbb"/></outline>
	</body></opml>`
	got, err := parseImport([]byte(opmlFile))
	if err != nil || len(got) != 2 {
		t.Fatalf("opml: %+v, %v", got, err)
	}
	if got[0].List != "" || got[0].Title != "Chan A" {
		t.Errorf("wrapper folder became a list: %+v", got[0])
	}
	if got[1].List != "Tech" || got[1].ID != "UCbbbbbbbbbbbbbbbbbbbbbb" || got[1].Title != "Chan B" {
		t.Errorf("folder not read as list: %+v", got[1])
	}

	// Folder names follow the Create list rules; feeds that are not channels count as failed.
	opmlFile = `<opml><body><outline text="   "><outline text="A" xmlUrl="https://www.youtube.com/feeds/videos.xml?channel_id=UCaaaaaaaaaaaaaaaaaaaaaa"/></outline>
		<outline text="` + strings.Repeat("é", 40) + `"><outline text="B" xmlUrl="https://www.youtube.com/feeds/videos.xml?channel_id=UCbbbbbbbbbbbbbbbbbbbbbb"/>
		<outline text="X" xmlUrl="https://example.com/feed"/></outline></body></opml>`
	got, err = parseImport([]byte(opmlFile))
	if err != nil || len(got) != 3 || got[0].List != "" || got[1].List != strings.Repeat("é", 30) || !got[2].Bad {
		t.Errorf("folder names and foreign feeds: %+v, %v", got, err)
	}

	csvFile := "Channel Id,Channel Url,Channel Title\nUCaaaaaaaaaaaaaaaaaaaaaa,http://www.youtube.com/channel/UCaaaaaaaaaaaaaaaaaaaaaa,\"A, with comma\"\n"
	got, err = parseImport([]byte("\xef\xbb\xbf" + csvFile))
	if err != nil || len(got) != 1 || got[0].Title != "A, with comma" {
		t.Errorf("takeout csv: %+v, %v", got, err)
	}

	got, err = parseImport([]byte("https://www.youtube.com/channel/UCaaaaaaaaaaaaaaaaaaaaaa\n\n@handle\n"))
	if err != nil || len(got) != 2 || got[0].ID == "" || got[1].Ref != "@handle" {
		t.Errorf("plain list: %+v, %v", got, err)
	}
	if _, err := parseImport([]byte("<opml><body></body></opml>")); err == nil {
		t.Error("empty OPML accepted")
	}

	// NewPipe JSON: only the channel ids count, never the words around them.
	newpipe := `{"app_version":"0.27","subscriptions":[{"service_id":0,"url":"https://www.youtube.com/channel/UCaaaaaaaaaaaaaaaaaaaaaa","name":"A"},
		{"service_id":0,"url":"https://www.youtube.com/channel/UCbbbbbbbbbbbbbbbbbbbbbb","name":"B"},{"url":"https://www.youtube.com/channel/UCaaaaaaaaaaaaaaaaaaaaaa"}]}`
	got, err = parseImport([]byte(newpipe))
	if err != nil || len(got) != 2 || got[0].Ref != "" || got[1].Ref != "" {
		t.Errorf("newpipe json: %+v, %v", got, err)
	}

	// Comments are skipped; a line that names no channel is not looked up.
	got, err = parseImport([]byte("# mine\n@handle\nhello world\n"))
	if err != nil || len(got) != 2 || got[0].Ref != "@handle" || !got[1].Bad {
		t.Errorf("text with junk: %+v, %v", got, err)
	}
	if _, err := parseImport([]byte("just some words\n")); err == nil {
		t.Error("a file without any channel was accepted")
	}
}

func TestOPMLRoundTrip(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.db.Exec(`INSERT INTO lists (user_id, name) SELECT id, 'Tech' FROM users`)
	a.db.Exec(`INSERT INTO list_channels (list_id, channel_id) SELECT id, ? FROM lists`, chanA)
	_, body := a.get("/channels/export.opml")
	got, err := parseImport([]byte(body))
	if err != nil || len(got) != 2 {
		t.Fatalf("export does not re-import: %+v, %v\n%s", got, err, body)
	}
	if got[0].ID != chanA || got[0].List != "" || got[1].List != "Tech" {
		t.Errorf("round trip lost data: %+v", got)
	}
}

// Every page renders completely: a template error would only be logged and
// leave a cut-off page with status 200.
func TestPagesRender(t *testing.T) {
	a := newApp(t)
	a.signUp()
	pages := map[string]string{
		"/": "Feed", "/later": "Watch later", "/history": "History", "/library": "Library",
		"/library/lists": "Library", "/library/import": "Import &amp; export",
		"/settings": "Settings", "/settings/profile": "Profile &amp; password", "/settings/preferences": "Preferences",
		"/settings/keys": "API keys", "/admin": "Status", "/admin/users": "Users", "/settings/sign-in": "Sign-in",
		"/settings/fetching": "Fetching", "/settings/defaults": "Defaults for everyone", "/settings/branding": "Branding",
	}
	for path, title := range pages {
		code, body := a.get(path)
		if code != http.StatusOK || !strings.Contains(body, `<h1 class="page-title">`+title) || !strings.Contains(body, "</html>") {
			t.Errorf("%s: status %d, title %q or end of page missing", path, code, title)
		}
	}
	// The pages' old addresses still lead to them, with their query (a flash message) kept.
	old := map[string]string{
		"/account": "Profile &amp; password", "/account/preferences": "Preferences", "/account/keys": "API keys",
		"/admin/sign-in": "Sign-in", "/admin/instance": "Fetching", "/admin/appearance": "Branding",
	}
	for path, title := range old {
		if code, body := a.get(path); code != http.StatusOK || !strings.Contains(body, `<h1 class="page-title">`+title) {
			t.Errorf("old address %s: status %d, does not lead to %q", path, code, title)
		}
	}
	noFollow := &http.Client{Jar: a.c.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Get(a.url + "/account/keys?x=1")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc := res.Header.Get("Location"); loc != "/settings/keys?x=1" {
		t.Errorf("/account/keys?x=1 redirects to %q, want /settings/keys?x=1", loc)
	}
}

// The sign-in and instance forms each send only their own fields; saving
// one must not reset the other's.
func TestInstanceSettingsPartial(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/settings", url.Values{"public_registration": {"0", "1"}})
	a.post("/admin/settings", url.Values{"retention_days": {"30"}})
	if v := db.Setting(a.db, "public_registration"); v != "1" {
		t.Errorf("public_registration = %q after saving the instance form, want 1", v)
	}
	if v := db.Setting(a.db, "retention_days"); v != "30" {
		t.Errorf("retention_days = %q, want 30", v)
	}
	a.post("/admin/settings", url.Values{"public_registration": {"0"}})
	if v := db.Setting(a.db, "public_registration"); v != "0" {
		t.Errorf("public_registration = %q after switching it off, want 0", v)
	}
}

// upload posts a multipart form the way a browser does (no fetch header).
func (a *app) upload(path string, fields map[string]string, files map[string][]byte) (int, string) {
	a.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	for k, data := range files {
		fw, _ := mw.CreateFormFile(k, k+".bin")
		fw.Write(data)
	}
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, a.url+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := a.c.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestWatchPage(t *testing.T) {
	a := newApp(t)
	a.signUp()
	_, body := a.get("/watch/video000001")
	for _, want := range []string{
		`class="preload rail sw-256"`, // the sidebar folds on the watch page, though the saved choice is "expanded"
		`controls=0&amp;disablekb=1&amp;fs=0`,
		`allow="autoplay; encrypted-media"`, // no picture-in-picture, no YouTube fullscreen
		`data-act="fullscreen"`,
		`class="up-next"`,
		`role="tablist"`,
		`aria-label="Open on YouTube"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("watch page lacks %s", want)
		}
	}
	for _, gone := range []string{`data-act="keys"`, `data-act="youtube"`} {
		if strings.Contains(body, gone) {
			t.Errorf("the control bar still has %s", gone)
		}
	}
	if _, body := a.get("/"); strings.Contains(body, `class="preload rail `) {
		t.Error("the feed is folded too")
	}
	a.post("/account/preferences", url.Values{"open_on_youtube": {"1"}})
	if _, body := a.get("/"); !strings.Contains(body, `href="https://www.youtube.com/watch?v=video000001"`) {
		t.Error("Play videos in YouTube does not link cards to youtube.com")
	}
}

func TestWatchTabs(t *testing.T) {
	a := newApp(t)
	a.signUp()
	tab := func(body, name string) (selected, shown bool) {
		t.Helper()
		b := regexp.MustCompile(`<button[^>]* id="tab-` + name + `"[^>]*>`).FindString(body)
		p := regexp.MustCompile(`<div[^>]* id="panel-` + name + `"[^>]*>`).FindString(body)
		if b == "" || p == "" || !strings.Contains(b, `aria-controls="panel-`+name+`"`) {
			t.Fatalf("no %s tab: %q %q", name, b, p)
		}
		return strings.Contains(b, `aria-selected="true"`), !strings.Contains(p, " hidden")
	}
	check := func(open string) {
		t.Helper()
		_, body := a.get("/watch/video000001")
		for _, name := range []string{"next", "comments"} {
			if selected, shown := tab(body, name); selected != (name == open) || shown != (name == open) {
				t.Errorf("%s remembered: tab %s selected=%v shown=%v", open, name, selected, shown)
			}
		}
	}
	check("next")
	a.post("/account/preferences", url.Values{"watch_tab": {"comments"}})
	check("comments")
	a.post("/account/preferences", url.Values{"watch_tab": {"nonsense"}})
	check("comments")
	a.post("/account/preferences", url.Values{"watch_tab": {"next"}})
	check("next")
}

func TestWatchContinues(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/lists", url.Values{"name": {"Science"}})
	var list, channel string
	if err := a.db.QueryRow(`SELECT id FROM lists`).Scan(&list); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT channel_id FROM videos WHERE id = 'video000001'`).Scan(&channel); err != nil {
		t.Fatal(err)
	}
	a.db.Exec(`INSERT INTO list_channels (list_id, channel_id) VALUES (?, ?)`, list, channel)
	a.post("/videos/older000001/later", url.Values{"on": {"1"}})
	for query, want := range map[string]string{
		"":                             "Continues your feed",
		"?from=later":                  "Continues Watch later",
		"?list=" + list:                "Continues Science",
		"?list=unknown":                "",
		"?channel=" + channel:          "Continues Chan A",
		"?q=o":                         "Continues search",
		"?channel=" + channel + "&q=o": "Continues search",
	} {
		_, body := a.get("/watch/video000001" + query)
		if want == "" {
			if !strings.Contains(body, "Nothing up next.") {
				t.Errorf("%q: no note for an empty Up next", query)
			}
		} else if !strings.Contains(body, "<span>"+want+"</span>") {
			t.Errorf("%q: Up next is not headed %q", query, want)
		}
	}
}

func TestSpeculationRules(t *testing.T) {
	a := newApp(t)
	a.signUp()
	res, err := a.c.Get(a.url + "/later")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Get("Speculation-Rules"); got != `"/speculation-rules.json"` {
		t.Fatalf("Speculation-Rules header = %q", got)
	}
	res, err = a.c.Get(a.url + "/speculation-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var rules struct {
		Prerender []struct {
			Where struct {
				HrefMatches []string `json:"href_matches"`
			}
		}
	}
	err = json.NewDecoder(res.Body).Decode(&rules)
	res.Body.Close()
	if err != nil || res.Header.Get("Content-Type") != "application/speculationrules+json" || len(rules.Prerender) != 1 {
		t.Fatalf("rules: %v, %q", err, res.Header.Get("Content-Type"))
	}
	for _, p := range rules.Prerender[0].Where.HrefMatches {
		if strings.HasPrefix(p, "/watch") || strings.Contains(p, "*") {
			t.Errorf("rule %q could prerender the player or a download", p)
		}
	}
}

func TestGroupDays(t *testing.T) {
	a := newApp(t)
	a.signUp()
	// Two videos alone get no heading: a heading per video or two leaves the grid empty.
	if _, body := a.get("/"); strings.Contains(body, `<h2 class="day">`) {
		t.Fatal("sparse feed got day headings")
	}
	now := time.Now().Unix()
	a.db.Exec(`INSERT INTO videos (id, channel_id, title, published_at) VALUES ('more0000001', ?, 'm1', ?), ('more0000002', ?, 'm2', ?)`, chanA, now-30, chanA, now-40)
	if _, body := a.get("/"); !strings.Contains(body, `<h2 class="day">`) {
		t.Fatal("day headings missing by default")
	}
	a.post("/account/preferences", url.Values{"group_days": {"0"}})
	if _, body := a.get("/"); strings.Contains(body, `<h2 class="day">`) || !strings.Contains(body, `class="videos"`) {
		t.Fatal("feed still grouped by day")
	}
}

func TestChannelPage(t *testing.T) {
	a := newApp(t)
	a.signUp()
	_, body := a.get("/?channel=" + chanA)
	if strings.Contains(body, `<h2 class="day">`) {
		t.Error("channel page is grouped by day")
	}
	for _, want := range []string{`class="channel-head"`, "Chan A", `action="/channels/` + chanA + `/delete"`, "youtube.com/channel/" + chanA} {
		if !strings.Contains(body, want) {
			t.Errorf("channel page misses %q", want)
		}
	}
	if _, body := a.post("/channels/"+chanA+"/delete", url.Values{"next": {"/"}, "confirm": {"1"}}); !strings.Contains(body, "Unsubscribed") || !strings.Contains(body, "Your subscriptions") {
		t.Errorf("unsubscribe from the channel page does not land on the feed: %.300s", body)
	}
	var n int
	a.db.QueryRow(`SELECT count(*) FROM subscriptions WHERE channel_id = ?`, chanA).Scan(&n)
	if n != 0 {
		t.Error("still subscribed")
	}
	// No longer followed: the page offers Subscribe, not Unsubscribe.
	_, body = a.get("/?channel=" + chanA)
	if strings.Contains(body, `/delete"`) || !strings.Contains(body, `name="channel" value="`+chanA+`"`) {
		t.Errorf("page of an unfollowed channel does not offer Subscribe: %.300s", body)
	}
}

func TestSidebarWidth(t *testing.T) {
	a := newApp(t)
	a.signUp()
	if _, body := a.get("/"); !strings.Contains(body, `class="preload sw-256"`) {
		t.Fatal("default width class missing")
	}
	a.post("/account/preferences", url.Values{"sidebar_width": {"304"}})
	a.post("/account/preferences", url.Values{"sidebar_width": {"300"}}) // not a 16px step: ignored
	a.post("/account/preferences", url.Values{"sidebar": {"collapsed"}})
	if _, body := a.get("/"); !strings.Contains(body, `class="preload rail sw-304"`) || !strings.Contains(body, `aria-valuenow="304"`) {
		t.Fatalf("width not kept: %.400s", body)
	}
}

func TestAppearance(t *testing.T) {
	a := newApp(t)
	a.signUp()
	var pngData bytes.Buffer
	png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	fields := map[string]string{"app_name": "MyTube", "layout": "plain", "primary": "custom", "primary_custom": "#E5484D", "radius": "0.5"}

	_, body := a.upload("/admin/appearance", fields, map[string][]byte{"logo": pngData.Bytes()})
	if !strings.Contains(body, "Branding saved") {
		t.Fatalf("save did not succeed: %.300s", body)
	}
	_, body = a.get("/")
	if !strings.Contains(body, "<title>MyTube</title>") && !strings.Contains(body, "MyTube</a>") {
		t.Error("the application name is not used")
	}
	if strings.Contains(body, `class="backdrop"`) {
		t.Error("plain layout still renders the backdrop photo")
	}
	if !strings.Contains(body, `<img src="/branding/logo?v=`) {
		t.Error("uploaded logo is not shown")
	}
	_, css := a.get("/branding/theme.css")
	if !strings.Contains(css, "--primary: #e5484d") || !strings.Contains(css, "--primary-fg: #000000") || !strings.Contains(css, "--radius-md: 6px") {
		t.Errorf("theme.css misses the saved values: %s", css)
	}

	// The logo is public, for the sign-in page.
	anon := &app{t: t, db: a.db, url: a.url, c: &http.Client{}}
	res, err := http.Get(a.url + "/branding/logo")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/png" {
		t.Errorf("logo: status %d, type %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if _, body := anon.get("/login"); !strings.Contains(body, "Sign in to MyTube") || !strings.Contains(body, `class="auth-bg"`) {
		t.Error("sign-in page misses the name or the background")
	}

	// Not an image: rejected, nothing stored.
	_, body = a.upload("/admin/appearance", fields, map[string][]byte{"background": []byte("<html>not an image</html>")})
	if !strings.Contains(body, "use a PNG, JPEG, WebP or GIF image") || db.Setting(a.db, "background_v") != "" {
		t.Error("a non-image background was accepted")
	}

	// Reset goes back to the built-in logo.
	a.post("/admin/appearance/reset", url.Values{"kind": {"logo"}, "confirm": {"1"}})
	if code, _ := anon.get("/branding/logo"); code != http.StatusNotFound {
		t.Errorf("logo after reset: status %d, want 404", code)
	}
}

func TestThemeCSS(t *testing.T) {
	if css := themeCSS("", "1.25"); strings.Contains(css, "--primary") || !strings.Contains(css, "--radius-3xl: 30px") {
		t.Errorf("default theme: %s", css)
	}
	if css := themeCSS("#ffc53d", "1"); !strings.Contains(css, "--primary-fg: #000000") {
		t.Errorf("light primary needs dark text: %s", css)
	}
	if css := themeCSS("#3e63dd", "1"); !strings.Contains(css, "--primary-fg: #ffffff") {
		t.Errorf("dark primary needs light text: %s", css)
	}
	if css := themeCSS("red;}", "1"); strings.Contains(css, "red") {
		t.Errorf("invalid color leaked into the stylesheet: %s", css)
	}
}

// Defaults for everyone take every preference the Preferences page shows, validated by the same list.
func TestDefaultsCoverPreferences(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/defaults", url.Values{"hide_live": {"0", "1"}, "watched_percent": {"75"}, "text_size": {"large"}})
	for key, want := range map[string]string{"hide_live": "1", "watched_percent": "75", "text_size": "large"} {
		if v := db.Setting(a.db, db.DefaultPrefix+key); v != want {
			t.Errorf("default %s = %q, want %q", key, v, want)
		}
	}
	a.post("/admin/defaults", url.Values{"watched_percent": {"10"}})
	if v := db.Setting(a.db, db.DefaultPrefix+"watched_percent"); v != "75" {
		t.Errorf("watched_percent default = %q after an out-of-range value, want 75 kept", v)
	}
	if _, body := a.get("/settings/defaults"); !strings.Contains(body, `name="text_size" value="large" checked`) {
		t.Error("the Defaults page does not show the stored default")
	}
}
