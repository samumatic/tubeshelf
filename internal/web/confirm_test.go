package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Every question names its action on the button, and the words live in confirm.go only.
func TestConfirmationWords(t *testing.T) {
	for action, c := range confirmations {
		if c.Button == "" || c.Detail == "" || !strings.HasSuffix(c.Title, "?") {
			t.Errorf("%s: needs a question, a detail line and a verb for the button: %+v", action, c)
		}
	}
	used := map[string]bool{}
	call := regexp.MustCompile(`\{\{confirm "([^"]+)"`)
	names, _ := fs.Glob(templateFS, "templates/*.html")
	for _, n := range names {
		src, _ := fs.ReadFile(templateFS, n)
		if strings.Contains(string(src), "data-confirm=") {
			t.Errorf("%s: writes data-confirm itself; use {{confirm}} and the table in confirm.go", n)
		}
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			used[m[1]] = true
			if _, ok := confirmations[m[1]]; !ok {
				t.Errorf("%s: no confirmation called %q", n, m[1])
			}
		}
	}
	for action := range confirmations {
		if !used[action] {
			t.Errorf("no button uses the confirmation %q", action)
		}
	}
}

func TestConfirmAttrsEscapeNames(t *testing.T) {
	got, err := confirmAttrs("delete-list", `"><script>`)
	if err != nil || strings.Contains(string(got), "<script>") || !strings.Contains(string(got), `data-confirm-button="Delete list"`) {
		t.Errorf("attributes %q, error %v", got, err)
	}
	for _, args := range [][]string{{"nope"}, {"delete-list"}, {"clear-history", "extra"}, {"delete-account"}} {
		if _, err := confirmAttrs(args[0], args[1:]...); err == nil {
			t.Errorf("confirm %q gives no error", args)
		}
	}
}

// Every confirmed route asks on a page first and acts once that page is sent.
func TestConfirmPage(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "name": {"Kim"}, "password": {"kim password"}})
	kim := a.userID("kim@example.com")
	seed := func(q string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	admin := a.userID("admin@example.com")
	seed(`INSERT INTO lists (id, user_id, name) VALUES (7, ?, 'Music'), (8, ?, 'Kids')`, admin, admin)
	seed(`INSERT INTO api_keys (id, user_id, name, key_hash, created_at) VALUES ('k1', ?, 'backup', 'h1', 0), ('k2', ?, 'other', 'h2', 0)`, admin, admin)
	seed(`INSERT INTO oidc_providers (id, name, issuer, client_id, client_secret) VALUES ('p1', 'IdP', 'https://idp.example', 'c', 'x')`)
	seed(`INSERT INTO settings (key, value) VALUES ('logo_v', 'x'), ('background_v', 'x')`)
	watch := func() { a.post("/videos/video000001/watched", url.Values{"on": {"1"}}) }

	steps := []struct {
		path, title, button, typed string
		form                       url.Values
		left                       string // counts what the action removes
		before                     func()
	}{
		{"/history/clear", "Clear your watch history?", "Clear history", "", nil, `SELECT count(*) FROM watch_state`, watch},
		{"/account/danger", "Clear your watch history?", "Clear history", "", url.Values{"action": {"history"}}, `SELECT count(*) FROM watch_state`, watch},
		{"/lists/7/delete", "Delete the list “Music”?", "Delete list", "", nil, `SELECT count(*) FROM lists WHERE id = 7`, nil},
		{"/account/keys/k1/delete", "Delete the API key “backup”?", "Delete key", "", nil, `SELECT count(*) FROM api_keys WHERE id = 'k1'`, nil},
		{"/admin/danger", "Delete every API key?", "Delete every key", "", url.Values{"action": {"keys"}}, `SELECT count(*) FROM api_keys`, nil},
		{"/admin/danger", "Sign everyone else out?", "Sign everyone out", "", url.Values{"action": {"sessions"}}, `SELECT count(*) FROM sessions WHERE user_id = '` + kim + `'`, func() { a.as("kim@example.com", "kim password") }},
		{"/admin/providers/p1/delete", "Delete the login provider “IdP”?", "Delete provider", "", nil, `SELECT count(*) FROM oidc_providers`, nil},
		{"/admin/appearance/reset", "Use the default logo?", "Use default logo", "", url.Values{"kind": {"logo"}}, `SELECT count(*) FROM settings WHERE key = 'logo_v' AND value != ''`, nil},
		{"/admin/appearance/reset", "Use the default background?", "Use default background", "", url.Values{"kind": {"background"}}, `SELECT count(*) FROM settings WHERE key = 'background_v' AND value != ''`, nil},
		{"/account/danger", "Delete all subscriptions?", "Delete subscriptions", "admin@example.com", url.Values{"action": {"subscriptions"}}, `SELECT count(*) FROM subscriptions WHERE user_id = '` + admin + `'`, nil},
		{"/channels/" + chanA + "/delete", "Unsubscribe from Chan A?", "Unsubscribe", "", url.Values{"next": {"/"}}, `SELECT count(*) FROM subscriptions WHERE user_id = '` + admin + `'`,
			func() {
				seed(`INSERT INTO subscriptions (user_id, channel_id, added_at) VALUES (?, ?, 0)`, admin, chanA)
			}},
		{"/admin/channels/" + chanA + "/remove", "Remove Chan A for everyone?", "Remove channel", "", nil, `SELECT count(*) FROM channels`, nil},
		{"/admin/users/" + kim, "Delete Kim?", "Delete user", "kim@example.com", url.Values{"action": {"delete"}}, `SELECT count(*) FROM users WHERE id = '` + kim + `'`, nil},
	}
	hidden := regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)
	for _, st := range steps {
		name := st.path + " " + st.form.Encode()
		if st.before != nil {
			st.before()
		}
		if a.count(st.left) == 0 {
			t.Fatalf("%s: nothing to remove, the test proves nothing", name)
		}
		// As a browser without JavaScript sends it.
		code, _, page := a.do(http.MethodPost, st.path, st.form.Encode(), "Content-Type", "application/x-www-form-urlencoded", "Referer", a.url+"/library?x=1")
		if code != http.StatusOK || !strings.Contains(page, "<h1>"+st.title+"</h1>") || !strings.Contains(page, `danger-solid">`+st.button+`</button>`) {
			t.Fatalf("%s: status %d, no page asking %q", name, code, st.title)
		}
		if a.count(st.left) == 0 {
			t.Fatalf("%s: ran without being confirmed", name)
		}
		if !strings.Contains(page, `<a class="button" href="/library?x=1">Back</a>`) {
			t.Errorf("%s: Back does not lead to the page before", name)
		}
		if strings.Contains(page, `name="confirm_typed"`) != (st.typed != "") {
			t.Errorf("%s: typed field on the wrong level", name)
		}
		_, main, _ := strings.Cut(page, `class="panel confirm-page"`)
		main, _, _ = strings.Cut(main, "</form>")
		form := url.Values{}
		for _, m := range hidden.FindAllStringSubmatch(main, -1) {
			form.Add(m[1], m[2])
		}
		if st.typed != "" {
			for _, wrong := range []string{"", "someone@else.example"} {
				form.Set("confirm_typed", wrong)
				_, body := a.post(st.path, form, "Referer", a.url+st.path)
				if a.count(st.left) == 0 {
					t.Fatalf("%s: ran with %q typed", name, wrong)
				}
				if !strings.Contains(body, "That does not match") || !strings.Contains(body, `href="/library?x=1">Back</a>`) {
					t.Errorf("%s: a wrong text does not ask again", name)
				}
			}
			form.Set("confirm_typed", " "+strings.ToUpper(st.typed)+" ")
		}
		code, body := a.post(st.path, form, "Referer", a.url+st.path)
		if code != http.StatusOK || strings.Contains(body, `class="flash error"`) {
			t.Errorf("%s: confirming ends on status %d or an error", name, code)
		}
		if a.count(st.left) != 0 {
			t.Errorf("%s: confirmed, but nothing happened", name)
		}
	}
}

// Someone else's list, key or a provider that is gone: no question that would show its name.
func TestConfirmDoesNotLeakNames(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/lists", url.Values{"name": {"Secret plans"}})
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "password": {"kim password"}})
	kim := a.as("kim@example.com", "kim password")
	path := fmt.Sprintf("/lists/%d/delete", a.count(`SELECT id FROM lists`))
	if _, body := kim.post(path, nil); strings.Contains(body, "Secret plans") || !strings.Contains(body, "no longer exists") {
		t.Error("the question shows another user's list name")
	}
}

func TestConfirmBackStaysOnSite(t *testing.T) {
	a := newApp(t)
	a.signUp()
	for _, to := range []string{"https://evil.example/", "//evil.example/", `/\evil.example`} {
		if _, body := a.post("/history/clear", url.Values{"confirm_back": {to}}); strings.Contains(body, "evil.example") {
			t.Errorf("Back leads to %q", to)
		}
	}
}

type removal struct {
	Message, Restore string
	Rows             json.RawMessage
}

func (a *app) remove(path string) (r removal) {
	a.t.Helper()
	_, body := a.post(path, nil)
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		a.t.Fatalf("%s: %v in %.200s", path, err, body)
	}
	return r
}

func TestUndoHistoryRemoval(t *testing.T) {
	a := newApp(t)
	a.signUp()
	me := a.userID("admin@example.com")
	row := `SELECT count(*) FROM watch_state WHERE user_id = ? AND video_id = 'video000001' AND progress = 123.5 AND watched = 1 AND updated_at = 1000`
	a.db.Exec(`INSERT INTO watch_state (user_id, video_id, progress, watched, updated_at) VALUES (?, 'video000001', 123.5, 1, 1000)`, me)
	r := a.remove("/history/video000001/remove")
	if a.count(`SELECT count(*) FROM watch_state`) != 0 || r.Message != "Removed from your history" {
		t.Fatalf("not removed: %+v", r)
	}
	if code, _ := a.post(r.Restore, url.Values{"rows": {string(r.Rows)}}); code != http.StatusNoContent || a.count(row, me) != 1 {
		t.Errorf("undo: status %d, row not as it was", code)
	}

	// Played again before Undo: the newer state stays.
	r = a.remove("/history/video000001/remove")
	a.post("/videos/video000001/progress", url.Values{"t": {"5"}, "d": {"600"}})
	a.post(r.Restore, url.Values{"rows": {string(r.Rows)}})
	if a.count(`SELECT count(*) FROM watch_state WHERE progress = 5 AND watched = 0`) != 1 {
		t.Error("undo overwrote newer progress")
	}

	for _, bad := range []string{"", "{}", `[{"id":"nope","updated":1}]`, `[{"id":"older000001","progress":-1,"updated":1}]`, `[{"id":"older000001","updated":99999999999}]`} {
		if code, _ := a.post("/history/restore", url.Values{"rows": {bad}}); code != http.StatusBadRequest {
			t.Errorf("restoring %q: status %d, want 400", bad, code)
		}
	}
	if a.count(`SELECT count(*) FROM watch_state`) != 1 {
		t.Error("a bad restore wrote something")
	}
}

func TestUndoClearWatchedLater(t *testing.T) {
	a := newApp(t)
	a.signUp()
	me := a.userID("admin@example.com")
	a.db.Exec(`INSERT INTO watch_later (user_id, video_id, added_at) VALUES (?, 'video000001', 100), (?, 'older000001', 200), (?, 'short000001', 300)`, me, me, me)
	a.db.Exec(`INSERT INTO watch_state (user_id, video_id, watched, updated_at) VALUES (?, 'video000001', 1, 1), (?, 'short000001', 1, 1)`, me, me)
	r := a.remove("/later/clear-watched")
	if a.count(`SELECT count(*) FROM watch_later`) != 1 || r.Message != "Removed 2 watched videos" {
		t.Fatalf("wrong videos removed: %+v", r)
	}
	a.post(r.Restore, url.Values{"rows": {string(r.Rows)}})
	if a.count(`SELECT count(*) FROM watch_later WHERE (video_id, added_at) IN (VALUES ('video000001', 100), ('older000001', 200), ('short000001', 300))`) != 3 {
		t.Error("undo does not put the videos back at their old place")
	}

	// Without JavaScript it acts and says so on the page.
	code, h, _ := a.do(http.MethodPost, "/later/clear-watched", "", "Content-Type", "application/x-www-form-urlencoded")
	if code != http.StatusSeeOther && code != http.StatusOK {
		t.Errorf("without JavaScript: status %d, %v", code, h)
	}
	if a.count(`SELECT count(*) FROM watch_later`) != 1 {
		t.Error("without JavaScript nothing was removed")
	}
}
