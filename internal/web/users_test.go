package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// An admin adds someone without a password, hands over the invite link, and
// that person chooses a password through it exactly once.
func TestInviteFlow(t *testing.T) {
	a := newApp(t)
	a.signUp()
	_, body := a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "name": {"Kim"}})
	m := regexp.MustCompile(`value="(http[^"]+/welcome\?t=[^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no invite link after adding a user without a password")
	}
	link := strings.ReplaceAll(m[1], "&amp;", "&")
	u, _ := url.Parse(link)
	token := u.Query().Get("t")
	guest := a.as("admin@example.com", "correct horse") // fresh jar; sign out below
	guest.post("/logout", nil)
	if _, body := guest.get("/welcome?t=" + url.QueryEscape(token)); !strings.Contains(body, "kim@example.com") {
		t.Fatal("welcome page does not show the invited email")
	}
	guest.post("/welcome", url.Values{"t": {token}, "password": {"kim password"}})
	a.as("kim@example.com", "kim password")
	if _, body := guest.get("/welcome?t=" + url.QueryEscape(token)); !strings.Contains(body, "already used") {
		t.Error("an invite link works twice")
	}
}

func TestPauseAndMustChange(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"lee@example.com"}, "password": {"temporary pw"}, "must_change": {"1"}})
	lee := a.as("lee@example.com", "temporary pw")
	if _, body := lee.get("/"); !strings.Contains(body, "Choose your own password") {
		t.Error("a temporary password does not lead to the password form")
	}
	id := a.userID("lee@example.com")
	a.post("/admin/users/"+id, url.Values{"action": {"pause"}})
	if code, body := lee.get("/"); code == 200 && strings.Contains(body, "Sign out") {
		t.Error("a paused user keeps their session")
	}
	if _, body := lee.post("/login", url.Values{"email": {"lee@example.com"}, "password": {"temporary pw"}}); !strings.Contains(body, "paused") {
		t.Error("a paused user is not told why sign-in fails")
	}
	a.post("/admin/users/"+id, url.Values{"action": {"resume"}})
	a.as("lee@example.com", "temporary pw")
}

func TestInstanceDefaults(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/defaults", url.Values{"view": {"list"}, "hide_shorts": {"0"}})
	if code, _ := a.post("/admin/defaults", url.Values{"view": {"bogus"}}); code == 200 {
		if v := a.count(`SELECT count(*) FROM settings WHERE key = 'default.view' AND value = 'bogus'`); v != 0 {
			t.Error("an unknown default value was stored")
		}
	}
	a.post("/admin/users", url.Values{"email": {"new@example.com"}, "password": {"new password"}})
	n := a.as("new@example.com", "new password")
	if _, body := n.get("/settings/preferences"); !strings.Contains(body, `value="list" checked`) && !strings.Contains(body, `value="list" selected`) {
		t.Error("an instance default does not reach a new user")
	}
}

func TestFailingChannelActions(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.db.Exec(`UPDATE channels SET fail_count = 4, last_error = 'gone'`)
	if _, body := a.get("/admin"); !strings.Contains(body, `id="failing"`) || !strings.Contains(body, "nav-dot") {
		t.Fatal("failing channels are not listed on Status")
	}
	_, body := a.get("/admin")
	link := regexp.MustCompile(`<a href="([^"]+)">Chan A</a> fails to update`).FindStringSubmatch(body)
	if link == nil {
		t.Fatal("a failing channel's name is not a link")
	}
	if code, page := a.get(html.UnescapeString(link[1])); code != http.StatusOK || !strings.Contains(page, `class="channel-head"`) {
		t.Errorf("a failing channel's link %s answers %d, want its channel page", link[1], code)
	}
	a.post("/admin/channels/"+chanA+"/retry", nil)
	if a.count(`SELECT fail_count FROM channels WHERE id = ?`, chanA) != 0 {
		t.Error("retry does not reset the backoff")
	}
	a.post("/admin/channels/"+chanA+"/remove", url.Values{"confirm": {"1"}})
	if a.count(`SELECT count(*) FROM channels WHERE id = ?`, chanA) != 0 {
		t.Error("remove leaves the channel")
	}
}

func TestRefreshChannelButton(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.db.Exec(`UPDATE channels SET next_fetch_at = 999999999999`)
	if _, body := a.get("/library"); !strings.Contains(body, `action="/channels/`+chanA+`/refresh"`) {
		t.Fatal("no refresh action on the channels page")
	}
	if code, _ := a.post("/channels/"+chanA+"/refresh", nil); code != 200 {
		t.Fatalf("refresh: status %d", code)
	}
	if a.count(`SELECT next_fetch_at FROM channels WHERE id = ?`, chanA) != 0 {
		t.Error("refresh does not make the channel due")
	}
	a.db.Exec(`DELETE FROM subscriptions`)
	a.db.Exec(`UPDATE channels SET next_fetch_at = 5`)
	if code, body := a.post("/channels/"+chanA+"/refresh", nil); code != 404 || !strings.Contains(body, "don't follow") {
		t.Errorf("refreshing a channel you don't follow: %d %s", code, body)
	}
	if a.count(`SELECT next_fetch_at FROM channels WHERE id = ?`, chanA) != 5 {
		t.Error("refreshing a channel you don't follow touched it")
	}
}

// A link with ?err= or ?msg= made elsewhere must not put its text on the page.
func TestFlashCannotBeSpoofed(t *testing.T) {
	a := newApp(t)
	a.signUp()
	for _, q := range []string{"/?err=Your+account+is+locked", "/?msg=Call+support", "/login?err=Session+expired"} {
		if _, body := a.get(q); strings.Contains(body, "account is locked") || strings.Contains(body, "Call support") || strings.Contains(body, "Session expired") {
			t.Errorf("%s: unsigned message shown", q)
		}
	}
	if _, body := a.post("/lists", url.Values{"name": {"Music"}}); !strings.Contains(body, "Created “Music”") {
		t.Error("a message the server wrote is not shown")
	}
}

func TestHistoryPages(t *testing.T) {
	a := newApp(t)
	a.signUp()
	id := a.userID("admin@example.com")
	for i := range 70 {
		vid := fmt.Sprintf("hist%07d", i)
		a.db.Exec(`INSERT INTO videos (id, channel_id, title, published_at, kind) VALUES (?, ?, ?, 0, 'video')`, vid, chanA, "H"+vid)
		a.db.Exec(`INSERT INTO watch_state (user_id, video_id, progress, watched, updated_at) VALUES (?, ?, 5, 1, ?)`, id, vid, 1000+i)
	}
	_, body := a.get("/history")
	m := regexp.MustCompile(`id="more" class="more button" href="([^"]+)"`).FindStringSubmatch(body)
	if m == nil || strings.Count(body, `class="history-item"`) != 60 {
		t.Fatalf("first page: %d items, more link %v", strings.Count(body, `class="history-item"`), m != nil)
	}
	_, frag := a.get("/history" + strings.ReplaceAll(m[1], "&amp;", "&") + "&fragment=1")
	if n := strings.Count(frag, `class="history-item"`); n != 10 || strings.Contains(frag, `id="more"`) {
		t.Errorf("second page: %d items", n)
	}
}

func TestLocalPathStaysOnSite(t *testing.T) {
	for _, p := range []string{"https://evil.example", "//evil.example", "/\\evil.example", "/\t/evil.example",
		"/\n/evil.example", "/\r/evil.example", "/x\\y", "evil.example", ""} {
		if got := localPath(p); got != "/" {
			t.Errorf("localPath(%q) = %q, want /", p, got)
		}
	}
	for _, p := range []string{"/", "/later", "/watch/abc?list=x&t=1", "/channels#top"} {
		if got := localPath(p); got != p {
			t.Errorf("localPath(%q) = %q, want it kept", p, got)
		}
	}
}

// Each person has their own page: switches post one field at a time, and an
// admin cannot change their own access.
func TestAdminUserPage(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"pat@example.com"}, "name": {"Pat"}, "password": {"pat password"}})
	id := a.userID("pat@example.com")
	if _, body := a.get("/admin/users/" + id); !strings.Contains(body, "pat@example.com") || !strings.Contains(body, `action="/admin/users/`+id+`/access"`) {
		t.Fatal("the user page does not show the user and their access switches")
	}
	if code, _ := a.get("/admin/users/nobody"); code != http.StatusNotFound {
		t.Errorf("an unknown user id gives %d, want 404", code)
	}
	pat := a.as("pat@example.com", "pat password")
	if code, _ := pat.get("/admin/users/" + id); code == http.StatusOK {
		t.Error("someone who is not an admin can open a user page")
	}
	if code, _ := a.post("/admin/users/"+id+"/access", url.Values{"admin": {"1"}}); code != http.StatusNoContent {
		t.Fatalf("access switch: status %d", code)
	}
	if a.count(`SELECT is_admin FROM users WHERE id = ?`, id) != 1 {
		t.Error("the admin switch did not save")
	}
	a.post("/admin/users/"+id+"/access", url.Values{"active": {"0"}})
	if a.count(`SELECT disabled FROM users WHERE id = ?`, id) != 1 || a.count(`SELECT count(*) FROM sessions WHERE user_id = ?`, id) != 0 {
		t.Error("turning off sign-in does not pause the account and end its sessions")
	}
	// Without JavaScript the form sends both, each switch as a hidden 0 then a ticked 1.
	a.post("/admin/users/"+id+"/access", url.Values{"admin": {"0"}, "active": {"0", "1"}})
	if a.count(`SELECT is_admin + disabled FROM users WHERE id = ?`, id) != 0 {
		t.Error("the access form without JavaScript does not save both switches")
	}
	me := a.userID("admin@example.com")
	if code, _ := a.post("/admin/users/"+me+"/access", url.Values{"admin": {"0"}}); code != http.StatusBadRequest {
		t.Errorf("changing your own access gives %d, want 400", code)
	}
	if a.count(`SELECT is_admin FROM users WHERE id = ?`, me) != 1 {
		t.Fatal("an admin removed their own admin rights")
	}
	_, body := a.post("/admin/users/"+id, url.Values{"action": {"delete"}, "confirm": {"1"}, "confirm_typed": {"pat@example.com"}}, "Referer", a.url+"/admin/users/"+id)
	if !strings.Contains(body, "Deleted Pat") || a.count(`SELECT count(*) FROM users WHERE id = ?`, id) != 0 {
		t.Error("deleting from the user page does not land on the users list")
	}
}

// Status lists what needs the admin, or says that nothing does.
func TestStatusNeedsAttention(t *testing.T) {
	a := newApp(t)
	a.signUp()
	if _, body := a.get("/admin"); !strings.Contains(body, "Nothing needs you") {
		t.Error("an instance with nothing to do does not say so")
	}
	a.post("/admin/users", url.Values{"email": {"sam@example.com"}, "name": {"Sam"}})
	if _, body := a.get("/admin"); !strings.Contains(body, "Sam has not chosen a password") {
		t.Error("an unused invite is not on Status")
	}
	a.db.Exec(`UPDATE users SET disabled = 1 WHERE email = 'sam@example.com'`)
	if _, body := a.get("/admin"); !strings.Contains(body, "Sam is paused") {
		t.Error("a paused account is not on Status")
	}
}

// Someone who stays signed in for weeks still counts as active.
func TestLastSeenFollowsUse(t *testing.T) {
	a := newApp(t)
	a.signUp()
	month := time.Now().Add(-30 * 24 * time.Hour).Unix()
	a.db.Exec(`UPDATE users SET last_login_at = ?, last_seen_at = ?`, month, month)
	a.get("/")
	if seen := a.count(`SELECT last_seen_at FROM users`); int64(seen) <= month {
		t.Fatal("using the app with an old session does not update last seen")
	}
	if a.count(`SELECT last_login_at FROM users`) != int(month) {
		t.Error("using the app changed the last sign-in time")
	}
	if _, body := a.get("/admin/users"); !strings.Contains(body, "1 active this week") {
		t.Error("the users header does not count someone who used the app this week")
	}
}

func TestUserListFilters(t *testing.T) {
	a := newApp(t)
	a.signUp()
	if _, body := a.get("/admin/users"); !strings.Contains(body, `data-filter-text="`) {
		t.Error("user rows have no filter text, so the filter box hides nothing")
	}
}
