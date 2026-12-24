package web

// Tests for handlers the earlier suites did not reach: account and admin
// actions, lists, history, the JSON API and cached media.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samumatic/tubeshelf/internal/auth"
)

const chanB = "UCbbbbbbbbbbbbbbbbbbbbbb"

// noFollow is a client that shows redirects instead of following them.
func (a *app) noFollow() *http.Client {
	return &http.Client{Jar: a.c.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (a *app) do(method, path, body string, headers ...string) (int, http.Header, string) {
	a.t.Helper()
	req, _ := http.NewRequest(method, a.url+path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := a.c.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

func TestChangePassword(t *testing.T) {
	a := newApp(t)
	a.signUp()
	other := a.as("admin@example.com", "correct horse")
	if _, body := a.post("/account/password", url.Values{"current": {"wrong one"}, "new": {"new password"}}); !strings.Contains(body, "Current password is wrong") {
		t.Error("a wrong current password is not refused")
	}
	if _, body := a.post("/account/password", url.Values{"current": {"correct horse"}, "new": {"short"}}); !strings.Contains(body, "at least 8 characters") {
		t.Error("a short new password is not refused")
	}
	if _, body := a.post("/account/password", url.Values{"current": {"correct horse"}, "new": {"new password"}}); !strings.Contains(body, "Password changed") {
		t.Fatal("password change failed")
	}
	if _, body := a.get("/"); !strings.Contains(body, "Sign out") {
		t.Error("changing the password signed out this device too")
	}
	if code, body := other.get("/settings/profile"); code == 200 && strings.Contains(body, "Sign out") {
		t.Error("other devices stay signed in after a password change")
	}
	if _, err := auth.Login(a.db, "admin@example.com", "correct horse"); err == nil {
		t.Error("the old password still works")
	}
	a.as("admin@example.com", "new password")
}

func TestAPIKeyShownOnceAndDeleted(t *testing.T) {
	a := newApp(t)
	a.signUp()
	_, body := a.post("/account/keys", url.Values{"name": {"  "}})
	if !strings.Contains(body, auth.APIKeyPrefix) || !strings.Contains(body, "API key") {
		t.Fatal("the new key is not shown after creating it")
	}
	if _, body := a.get("/settings/keys"); strings.Contains(body, auth.APIKeyPrefix) {
		t.Error("the key is shown a second time")
	}
	var id, name string
	a.db.QueryRow(`SELECT id, name FROM api_keys`).Scan(&id, &name)
	if name != "API key" {
		t.Errorf("blank key name stored as %q, want the default", name)
	}
	// Another user's key id deletes nothing.
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "password": {"kim password"}})
	kim := a.as("kim@example.com", "kim password")
	kim.post("/account/keys/"+id+"/delete", url.Values{"confirm": {"1"}})
	if a.count(`SELECT count(*) FROM api_keys`) != 1 {
		t.Error("a user deleted someone else's API key")
	}
	a.post("/account/keys/"+id+"/delete", url.Values{"confirm": {"1"}})
	if a.count(`SELECT count(*) FROM api_keys`) != 0 {
		t.Error("the owner could not delete their key")
	}
}

func TestUnlinkSSO(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"sso@example.com"}})
	id := a.userID("sso@example.com")
	a.db.Exec(`UPDATE users SET oidc_issuer = 'https://idp.example', oidc_subject = 'sub1' WHERE id = ?`, id)
	tok, _ := auth.NewSession(a.db, id)
	u, _ := url.Parse(a.url)
	sso := &app{t: t, db: a.db, url: a.url, c: &http.Client{Jar: newJar(u, tok)}}
	if _, body := sso.post("/account/unlink", nil); !strings.Contains(body, "Set a password first") {
		t.Error("an account without a password could unlink its only way to sign in")
	}
	if a.count(`SELECT count(*) FROM users WHERE id = ? AND oidc_subject IS NOT NULL`, id) != 1 {
		t.Fatal("unlinked without a password")
	}
	auth.SetPassword(a.db, id, "a password")
	tok, _ = auth.NewSession(a.db, id)
	sso.c.Jar = newJar(u, tok)
	sso.post("/account/unlink", nil)
	if a.count(`SELECT count(*) FROM users WHERE id = ? AND oidc_subject IS NULL`, id) != 1 {
		t.Error("unlink with a password did not detach the provider")
	}
}

func newJar(u *url.URL, tok string) http.CookieJar {
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: tok, Path: "/"}})
	return jar
}

func TestListRenameAndOrder(t *testing.T) {
	a := newApp(t)
	a.signUp()
	uid := a.userID("admin@example.com")
	for _, n := range []string{"One", "Two", "Three"} {
		a.post("/lists", url.Values{"name": {n}})
	}
	names := func() string {
		var out []string
		for _, l := range (&Server{DB: a.db}).lists(uid) {
			out = append(out, l.Name)
		}
		return strings.Join(out, ",")
	}
	idOf := func(name string) (id string) {
		a.db.QueryRow(`SELECT id FROM lists WHERE name = ?`, name).Scan(&id)
		return id
	}
	if got := names(); got != "One,Two,Three" {
		t.Fatalf("lists in order %s", got)
	}
	a.post("/lists/"+idOf("Three")+"", url.Values{"action": {"up"}})
	if got := names(); got != "One,Three,Two" {
		t.Errorf("after moving Three up: %s", got)
	}
	a.post("/lists/"+idOf("One"), url.Values{"action": {"up"}}) // already first: nothing happens
	a.post("/lists/"+idOf("Two"), url.Values{"action": {"down"}})
	if got := names(); got != "One,Three,Two" {
		t.Errorf("moving past either end changed the order: %s", got)
	}
	if _, body := a.post("/lists/"+idOf("One"), url.Values{"action": {"rename"}, "name": {"Two"}}); !strings.Contains(body, "already have a list called") {
		t.Error("renaming onto another list's name is not refused")
	}
	if _, body := a.post("/lists/"+idOf("One"), url.Values{"action": {"rename"}, "name": {strings.Repeat("x", 61)}}); !strings.Contains(body, "1 to 60 characters") {
		t.Error("a 61-character list name is accepted")
	}
	a.post("/lists/"+idOf("One"), url.Values{"action": {"rename"}, "name": {" First "}})
	if got := names(); got != "First,Three,Two" {
		t.Errorf("after rename: %s", got)
	}
	if code, _ := a.post("/lists/"+idOf("First"), url.Values{"action": {"explode"}}); code != http.StatusBadRequest {
		t.Errorf("unknown list action: status %d, want 400", code)
	}
}

func TestWatchLaterAndHistoryClearing(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/videos/video000001/later", url.Values{"on": {"1"}})
	a.post("/videos/older000001/later", url.Values{"on": {"1"}})
	a.post("/videos/video000001/watched", url.Values{"on": {"1"}})
	if _, body := a.post("/later/clear-watched", nil); !strings.Contains(body, "Removed 1 watched video") {
		t.Error("clear watched does not say it removed one video")
	}
	if a.count(`SELECT count(*) FROM watch_later`) != 1 {
		t.Error("clear watched removed the wrong videos")
	}

	a.post("/videos/older000001/watched", url.Values{"on": {"1"}})
	a.post("/history/video000001/remove", nil)
	if a.count(`SELECT count(*) FROM watch_state WHERE video_id = 'video000001'`) != 0 {
		t.Error("remove from history kept the video")
	}
	a.post("/history/clear", nil)
	if a.count(`SELECT count(*) FROM watch_state`) != 1 {
		t.Error("history was cleared without being confirmed")
	}
	if _, body := a.post("/history/clear", url.Values{"confirm": {"1"}}); !strings.Contains(body, "Cleared 1 video from your history") {
		t.Error("clearing history does not count what it cleared")
	}
}

func TestInstanceDanger(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "password": {"kim password"}})
	kim := a.as("kim@example.com", "kim password")
	auth.NewAPIKey(a.db, a.userID("kim@example.com"), "k")
	auth.NewAPIKey(a.db, a.userID("admin@example.com"), "a")

	a.post("/admin/danger", url.Values{"action": {"sessions"}})
	if _, body := kim.get("/"); !strings.Contains(body, "Sign out") {
		t.Fatal("sign everyone out ran without being confirmed")
	}
	a.post("/admin/danger", url.Values{"action": {"sessions"}, "confirm": {"1"}})
	if _, body := kim.get("/"); strings.Contains(body, "Sign out") {
		t.Error("another user stays signed in")
	}
	if _, body := a.get("/"); !strings.Contains(body, "Sign out") {
		t.Error("the admin signed themselves out")
	}
	a.post("/admin/danger", url.Values{"action": {"keys"}, "confirm": {"1"}})
	if a.count(`SELECT count(*) FROM api_keys`) != 0 {
		t.Error("delete all API keys left some")
	}
	if code, _ := a.post("/admin/danger", url.Values{"action": {"nope"}, "confirm": {"1"}}); code != http.StatusBadRequest {
		t.Errorf("unknown danger action: status %d", code)
	}
	if code, _ := kim.post("/admin/danger", url.Values{"action": {"keys"}, "confirm": {"1"}}); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("non-admin reached instance danger: status %d", code)
	}
}

func TestHideChecklist(t *testing.T) {
	a := newApp(t)
	a.signUp()
	if _, body := a.get("/admin"); !strings.Contains(body, "Getting started") {
		t.Fatal("a fresh instance shows no checklist")
	}
	a.post("/admin/checklist/hide", nil)
	if _, body := a.get("/admin"); strings.Contains(body, "Getting started") {
		t.Error("the checklist shows after hiding it")
	}
}

func TestAdminUpdateUser(t *testing.T) {
	a := newApp(t)
	a.signUp()
	me := a.userID("admin@example.com")
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "name": {"Kim"}, "password": {"kim password"}})
	a.post("/admin/users", url.Values{"email": {"lee@example.com"}, "password": {"lee password"}})
	kim := a.userID("kim@example.com")
	post := func(id string, form url.Values) string {
		_, body := a.post("/admin/users/"+id, form)
		return body
	}

	if body := post(me, url.Values{"action": {"admin"}, "on": {"0"}}); !strings.Contains(body, "cannot change your own admin rights") {
		t.Error("an admin removed their own admin rights")
	}
	post(kim, url.Values{"action": {"admin"}, "on": {"1"}})
	if a.count(`SELECT is_admin FROM users WHERE id = ?`, kim) != 1 {
		t.Error("making Kim admin did not stick")
	}
	post(kim, url.Values{"action": {"admin"}, "on": {"0"}})
	if a.count(`SELECT is_admin FROM users WHERE id = ?`, kim) != 0 {
		t.Error("removing Kim's admin rights did not stick")
	}

	if body := post(kim, url.Values{"action": {"profile"}, "name": {"Kim"}, "email": {"not-an-email"}}); !strings.Contains(body, "valid email") {
		t.Error("an invalid email is accepted")
	}
	if body := post(kim, url.Values{"action": {"profile"}, "name": {"Kim"}, "email": {"LEE@example.com"}}); !strings.Contains(body, "already registered") {
		t.Error("another user's email (other case) is accepted")
	}
	post(kim, url.Values{"action": {"profile"}, "name": {"Kimberly"}, "email": {"kimberly@example.com"}})
	if a.count(`SELECT count(*) FROM users WHERE id = ? AND name = 'Kimberly' AND email = 'kimberly@example.com'`, kim) != 1 {
		t.Error("profile edit did not stick")
	}

	post(kim, url.Values{"action": {"password"}, "password": {"temp password"}, "must_change": {"1"}})
	if a.count(`SELECT must_change_password FROM users WHERE id = ?`, kim) != 1 {
		t.Error("must_change not set with a new password")
	}
	a.as("kimberly@example.com", "temp password")
	if body := post(kim, url.Values{"action": {"password"}, "password": {"short"}}); !strings.Contains(body, "at least 8") {
		t.Error("a short password set by an admin is accepted")
	}

	if body := post(me, url.Values{"action": {"pause"}}); !strings.Contains(body, "cannot pause your own account") {
		t.Error("an admin paused their own account")
	}
	if body := post(me, url.Values{"action": {"delete"}, "confirm": {"1"}}); !strings.Contains(body, "own account from") {
		t.Error("an admin deleted themselves from the users page")
	}
	post(kim, url.Values{"action": {"delete"}})
	if a.count(`SELECT count(*) FROM users WHERE id = ?`, kim) != 1 {
		t.Error("deleted without being confirmed")
	}
	post(kim, url.Values{"action": {"delete"}, "confirm": {"1"}, "confirm_typed": {"kimberly@example.com"}})
	if a.count(`SELECT count(*) FROM users WHERE id = ?`, kim) != 0 {
		t.Error("delete with confirmation kept the user")
	}
	if body := post(kim, url.Values{"action": {"admin"}, "on": {"1"}}); !strings.Contains(body, "no longer exists") {
		t.Error("acting on a deleted user does not say so")
	}
	if code, _ := a.post("/admin/users/"+a.userID("lee@example.com"), url.Values{"action": {"bogus"}}); code != http.StatusBadRequest {
		t.Errorf("unknown user action: status %d", code)
	}
	// The invite action leads to the invite link for someone without a password.
	a.post("/admin/users", url.Values{"email": {"new@example.com"}})
	if body := post(a.userID("new@example.com"), url.Values{"action": {"invite"}}); !strings.Contains(body, "/welcome?t=") {
		t.Error("the invite action shows no link")
	}
}

func TestAdminUsersSort(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"aaa@example.com"}, "name": {"Zed"}, "password": {"zed password"}})
	for _, sort := range []string{"name", "joined", "login", "bogus"} {
		if code, body := a.get("/admin/users?sort=" + sort); code != 200 || !strings.Contains(body, "Zed") {
			t.Errorf("users sorted by %s: status %d", sort, code)
		}
	}
	_, byName := a.get("/admin/users?sort=name")
	if strings.Index(byName, "admin@example.com") > strings.Index(byName, "Zed") {
		t.Error("sort by name puts Zed before admin")
	}
}

func TestAdminSaveProvider(t *testing.T) {
	a := newApp(t)
	a.signUp()
	// Off, so the issuer is not contacted.
	form := url.Values{"name": {"Pocket"}, "issuer": {"https://idp.example"}, "client_id": {"cid"}, "client_secret": {"sec"}}
	if _, body := a.post("/admin/providers", form); !strings.Contains(body, "It is off") {
		t.Fatalf("saving a disabled provider: %s", flashOf(body))
	}
	if _, body := a.post("/admin/providers", url.Values{"name": {"pocket"}, "issuer": {"https://other.example"}, "client_id": {"c"}, "client_secret": {"s"}}); !strings.Contains(body, "already called") {
		t.Error("a second provider with the same name (other case) is accepted")
	}
	var id, secret string
	a.db.QueryRow(`SELECT id, client_secret FROM oidc_providers`).Scan(&id, &secret)
	if secret == "sec" || secret == "" {
		t.Error("the client secret is stored in plain text")
	}
	// Saving the same provider again under its own name is fine, and an admin group is explained.
	form.Set("id", id)
	form.Set("admin_group", "admins")
	if _, body := a.post("/admin/providers", form); !strings.Contains(body, "Admin rights now follow the admins group") {
		t.Errorf("re-saving a provider: %s", flashOf(body))
	}
	if n := a.count(`SELECT count(*) FROM oidc_providers`); n != 1 {
		t.Errorf("re-saving created a second provider (%d)", n)
	}
}

func flashOf(body string) string {
	i := strings.Index(body, `class="flash`)
	if i < 0 {
		return "(no message)"
	}
	return body[i:min(len(body), i+300)]
}

func TestRegister(t *testing.T) {
	a := newApp(t)
	a.signUp()
	anon := &app{t: t, db: a.db, url: a.url, c: &http.Client{}}
	if code, _, _ := anon.do("GET", "/register", ""); code != 200 {
		// Follows to /login while closed.
		t.Errorf("register page while closed: status %d", code)
	}
	a.post("/admin/settings", url.Values{"public_registration": {"0", "1"}})
	if _, body := anon.get("/register"); !strings.Contains(body, `name="password"`) {
		t.Error("register page has no form while registration is open")
	}
	anon.post("/register", url.Values{"email": {"new@example.com"}, "password": {""}})
	if a.count(`SELECT count(*) FROM users WHERE email = 'new@example.com'`) != 0 {
		t.Error("registered without a password")
	}
	jar, _ := cookiejar.New(nil)
	anon.c.Jar = jar
	if _, body := anon.post("/register", url.Values{"email": {"new@example.com"}, "password": {"new password"}}); !strings.Contains(body, "Sign out") {
		t.Error("registering does not sign in")
	}
	if a.count(`SELECT count(*) FROM users WHERE email = 'new@example.com' AND source = 'register' AND is_admin = 0`) != 1 {
		t.Error("registered user missing, an admin, or without source")
	}
}

func TestNotFoundAndOldPaths(t *testing.T) {
	a := newApp(t)
	a.signUp()
	code, _, body := a.do("GET", "/no/such/page", "")
	if code != http.StatusNotFound || !strings.Contains(body, "<html") {
		t.Errorf("missing page: status %d, html %v", code, strings.Contains(body, "<html"))
	}
	if code, _, body := a.do("GET", "/no/such/page", "", "X-Requested-With", "fetch"); code != http.StatusNotFound || strings.Contains(body, "<html") {
		t.Errorf("missing page for app.js: status %d", code)
	}
	if code, _, body := a.do("GET", "/watch/bad", ""); code != http.StatusNotFound || !strings.Contains(body, "<html") {
		t.Errorf("watch page with a bad id: status %d", code)
	}
	res, err := a.noFollow().Get(a.url + "/admin/instance?x=1")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMovedPermanently || res.Header.Get("Location") != "/settings/fetching?x=1" {
		t.Errorf("old admin path: %d to %q", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestJSONAPI(t *testing.T) {
	a := newApp(t)
	a.signUp()
	ytSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, chanB) && r.URL.Path != "/@bee" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `<link rel="canonical" href="https://www.youtube.com/channel/`+chanB+`"><meta property="og:title" content="Bee &amp; Co">`)
	}))
	defer ytSrv.Close()
	a.yt.BaseURL = ytSrv.URL
	uid := a.userID("admin@example.com")
	key, _ := auth.NewAPIKey(a.db, uid, "script")
	api := &app{t: t, db: a.db, url: a.url, c: &http.Client{}}
	call := func(method, path, body string) (int, http.Header, string) {
		return api.do(method, path, body, "Authorization", "Bearer "+key, "Content-Type", "application/json")
	}

	if code, _, _ := call("POST", "/api/subscriptions", `nope`); code != http.StatusBadRequest {
		t.Errorf("bad JSON: status %d", code)
	}
	if code, _, _ := call("POST", "/api/subscriptions", `{"channel": "  "}`); code != http.StatusBadRequest {
		t.Errorf("blank channel: status %d", code)
	}
	if code, _, _ := call("POST", "/api/subscriptions", `{"channel": "@nobody"}`); code != http.StatusNotFound {
		t.Errorf("unknown channel: status %d", code)
	}
	code, _, body := call("POST", "/api/subscriptions", `{"input": "@bee"}`) // v1 field name
	var got map[string]string
	json.Unmarshal([]byte(body), &got)
	if code != http.StatusCreated || got["channelId"] != chanB || got["title"] != "Bee & Co" {
		t.Errorf("subscribe: %d %s", code, body)
	}
	if code, _, _ := call("POST", "/api/subscriptions", `{"channel": "`+chanB+`"}`); code != http.StatusOK {
		t.Errorf("subscribing twice: status %d, want 200", code)
	}

	if code, _, body := call("GET", "/api/videos", ""); code != http.StatusBadRequest || !strings.Contains(body, "q is required") {
		t.Errorf("videos without q: %d %s", code, body)
	}
	a.post("/videos/video000001/watched", url.Values{"on": {"1"}})
	code, _, body = call("GET", "/api/videos?q=regular", "")
	var vids []map[string]any
	json.Unmarshal([]byte(body), &vids)
	if code != 200 || len(vids) != 1 || vids[0]["id"] != "video000001" || vids[0]["watched"] != true {
		t.Errorf("video search ignores watched videos or finds the wrong ones: %d %s", code, body)
	}
	if _, _, body := call("GET", "/api/videos?q=short", ""); !strings.Contains(body, "short000001") {
		t.Error("video search hides Shorts although the feed setting should not apply")
	}

	if code, _, _ := call("DELETE", "/api/subscriptions/"+chanB, ""); code != http.StatusNoContent {
		t.Errorf("unsubscribe: status %d", code)
	}
	if code, _, _ := call("DELETE", "/api/subscriptions?channelId="+chanA, ""); code != http.StatusNoContent {
		t.Errorf("v1 unsubscribe: status %d", code)
	}
	if n := a.count(`SELECT count(*) FROM subscriptions WHERE user_id = ?`, uid); n != 0 {
		t.Errorf("%d subscriptions left after unsubscribing from both", n)
	}

	code, h, body := call("PUT", "/api/videos", "")
	if code != http.StatusMethodNotAllowed || h.Get("Allow") != "GET" || !strings.Contains(body, "use GET") {
		t.Errorf("wrong method: %d Allow=%q %s", code, h.Get("Allow"), body)
	}
	if code, h, _ := call("PATCH", "/api/subscriptions/"+chanA, ""); code != http.StatusMethodNotAllowed || h.Get("Allow") != "DELETE" {
		t.Errorf("PATCH on a subscription: %d Allow=%q", code, h.Get("Allow"))
	}
	if code, _, body := call("GET", "/api/nothing", ""); code != http.StatusNotFound || !strings.Contains(body, `"error"`) {
		t.Errorf("unknown endpoint: %d %s", code, body)
	}
	if code, _, body := api.do("GET", "/api/version", ""); code != 200 || !strings.Contains(body, `"test"`) {
		t.Errorf("version: %d %s", code, body)
	}
}

func TestAPIWatched(t *testing.T) {
	a := newApp(t)
	a.signUp()
	var uid string
	a.db.QueryRow(`SELECT id FROM users`).Scan(&uid)
	key, _ := auth.NewAPIKey(a.db, uid, "script")
	api := &app{t: t, db: a.db, url: a.url, c: &http.Client{}}
	ask := func(etag string) (int, string, []map[string]any) {
		code, h, body := api.do("GET", "/api/watched", "", "Authorization", "Bearer "+key, "If-None-Match", etag)
		var out []map[string]any
		json.Unmarshal([]byte(body), &out)
		return code, h.Get("ETag"), out
	}

	if code, _, _ := api.do("GET", "/api/watched", ""); code != http.StatusUnauthorized {
		t.Errorf("without a key: status %d", code)
	}
	if code, _, body := api.do("GET", "/api/watched", "", "X-API-Key", key); code != 200 || body != "[]" {
		t.Errorf("nothing watched yet: %d %s", code, body)
	}
	a.post("/videos/video000001/watched", url.Values{"on": {"1"}})
	a.post("/videos/notstored01/watched", url.Values{"on": {"1"}}) // e.g. imported from version 1
	a.post("/videos/short000001/progress", url.Values{"t": {"5"}, "d": {"50"}})
	other, err := auth.CreateUser(a.db, "other@example.com", "", "password1", false)
	if err != nil {
		t.Fatal(err)
	}
	a.db.Exec(`INSERT INTO watch_state (user_id, video_id, watched, updated_at) VALUES (?, 'video000002', 1, 300)`, other.ID)
	a.db.Exec(`UPDATE watch_state SET updated_at = 100 WHERE video_id = 'video000001'`)
	a.db.Exec(`UPDATE watch_state SET updated_at = 200 WHERE video_id = 'notstored01'`)

	code, etag, got := ask("")
	if code != 200 || len(got) != 2 || got[0]["id"] != "notstored01" || got[0]["title"] != "" || got[1]["id"] != "video000001" {
		t.Fatalf("watched: %d %v", code, got)
	}
	if v := got[1]; v["title"] == "" || v["channelId"] != chanA || v["channel"] == "" || v["watchedAt"] != 100.0 {
		t.Errorf("details are missing: %v", v)
	}
	if code, _, _ := ask(etag); code != http.StatusNotModified {
		t.Errorf("unchanged: status %d, want 304", code)
	}
	a.post("/history/video000001/remove", nil)
	if code, _, got := ask(etag); code != 200 || len(got) != 1 {
		t.Errorf("after removing one: %d %v", code, got)
	}
}

func TestAddChannelByName(t *testing.T) {
	a := newApp(t)
	a.signUp()
	ytSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.URL.Path, "/@beeandco") {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `<link rel="canonical" href="https://www.youtube.com/channel/`+chanB+`"><meta property="og:title" content="Bee and Co">`)
	}))
	defer ytSrv.Close()
	a.yt.BaseURL = ytSrv.URL

	if _, body := a.post("/channels", url.Values{"channel": {"  "}}); !strings.Contains(body, "Type a channel") {
		t.Error("an empty channel is not refused")
	}
	// A name is tried as a handle without its spaces.
	if _, body := a.post("/channels", url.Values{"channel": {"Bee and Co"}}); !strings.Contains(body, "Subscribed to Bee and Co") {
		t.Errorf("subscribe by name: %s", flashOf(body))
	}
	if _, body := a.post("/channels", url.Values{"channel": {"bee AND co"}}); !strings.Contains(body, "already follow Bee and Co") {
		t.Errorf("a name this server knows is not matched: %s", flashOf(body))
	}
	_, body := a.post("/channels", url.Values{"channel": {"youtube.com/@missing"}})
	if !strings.Contains(body, "find a YouTube channel") || !strings.Contains(body, `value="youtube.com/@missing"`) {
		t.Error("a channel that is not found loses what was typed")
	}
}

func TestMediaCache(t *testing.T) {
	a := newApp(t)
	a.signUp()
	hits := 0
	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/text" {
			io.WriteString(w, "not an image")
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		io.WriteString(w, "jpeg bytes")
	}))
	defer img.Close()
	dir := t.TempDir()
	s := &Server{DB: a.db, DataDir: dir, media: img.Client()}
	path := filepath.Join(dir, "thumbs", "x.jpg")
	ctx := context.Background()
	if err := s.fetchImage(ctx, img.URL+"/text", path); err == nil {
		t.Error("a response that is not an image is cached")
	}
	if err := s.fetchImage(ctx, img.URL+"/img", path); err != nil {
		t.Fatal(err)
	}
	if err := s.fetchImage(ctx, img.URL+"/img", path); err != nil || hits != 2 {
		t.Errorf("a cached image is downloaded again (%d requests)", hits)
	}
	if b, _ := os.ReadFile(path); string(b) != "jpeg bytes" {
		t.Errorf("cached image holds %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "thumbs", "tmp-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}

	// Prune drops files whose video or channel is gone.
	os.MkdirAll(filepath.Join(dir, "avatars"), 0o755)
	os.WriteFile(filepath.Join(dir, "thumbs", "video000001.jpg"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "avatars", chanA+".jpg"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "avatars", chanB+".jpg"), nil, 0o644)
	s.PruneMedia()
	for name, want := range map[string]bool{"thumbs/x.jpg": false, "thumbs/video000001.jpg": true,
		"avatars/" + chanA + ".jpg": true, "avatars/" + chanB + ".jpg": false} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("after prune, %s exists = %v, want %v", name, err == nil, want)
		}
	}
}

func TestMediaRoutesRefuseUnknownIDs(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.db.Exec(`INSERT INTO channels (id, title, thumbnail) VALUES (?, 'B', 'https://evil.example/a.jpg')`, chanB)
	for _, p := range []string{"/thumb/notinthedb.jpg", "/thumb/../../etc", "/avatar/" + chanB, "/avatar/nope", "/videos/bad/segments"} {
		if code, _ := a.get(p); code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", p, code)
		}
	}
}

// rewrite sends every request of a client to one test server.
type rewrite struct{ to *url.URL }

func (rw rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = rw.to.Scheme, rw.to.Host
	return http.DefaultTransport.RoundTrip(r)
}

func TestSponsorSegments(t *testing.T) {
	a := newApp(t)
	var asked []string
	sb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/fail") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		io.WriteString(w, `[{"videoID":"other000001","segments":[{"segment":[1,2]}]},
			{"videoID":"video000001","segments":[{"segment":[10.5,20]},{"segment":[30,40]}]}]`)
	}))
	defer sb.Close()
	u, _ := url.Parse(sb.URL)
	s := &Server{DB: a.db, media: &http.Client{Transport: rewrite{u}}}

	segs, err := s.fetchSegments(context.Background(), "video000001")
	if err != nil || len(segs) != 2 || segs[0] != [2]float64{10.5, 20} {
		t.Fatalf("segments %v, err %v", segs, err)
	}
	if len(asked) != 1 || strings.Contains(asked[0], "video000001") || len(asked[0]) != len("/api/skipSegments/")+4 {
		t.Errorf("SponsorBlock was asked %v: it must get a 4-character hash prefix only", asked)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/videos/video000001/segments", nil)
	req.SetPathValue("id", "video000001")
	s.sponsorSegments(rec, req)
	s.sponsorSegments(httptest.NewRecorder(), req)
	if len(asked) != 2 || !strings.Contains(rec.Body.String(), "[10.5,20]") {
		t.Errorf("second request not served from cache (%d lookups): %s", len(asked), rec.Body.String())
	}
}
