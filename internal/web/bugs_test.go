package web

// Regression tests for bugs found in the December 2026 test sweep.

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Videos marked in the same second (a v1 import, quick clicks) must not fall
// between two history pages.
func TestHistoryPagesKeepSameSecondVideos(t *testing.T) {
	a := newApp(t)
	a.signUp()
	id := a.userID("admin@example.com")
	for i := range 70 {
		vid := fmt.Sprintf("same%07d", i)
		a.db.Exec(`INSERT INTO videos (id, channel_id, title, published_at, kind) VALUES (?, ?, ?, 0, 'video')`, vid, chanA, "S"+vid)
		a.db.Exec(`INSERT INTO watch_state (user_id, video_id, progress, watched, updated_at) VALUES (?, ?, 5, 1, 1000)`, id, vid)
	}
	seen := map[string]bool{}
	item := regexp.MustCompile(`/watch/(same\d{7})`)
	more := regexp.MustCompile(`id="more" class="more button" href="([^"]+)"`)
	path := "/history"
	for page := 0; path != "" && page < 5; page++ {
		_, body := a.get(path)
		for _, m := range item.FindAllStringSubmatch(body, -1) {
			seen[m[1]] = true
		}
		path = ""
		if m := more.FindStringSubmatch(body); m != nil {
			path = "/history" + strings.ReplaceAll(m[1], "&amp;", "&") + "&fragment=1"
		}
	}
	if len(seen) != 70 {
		t.Errorf("history pages show %d of 70 videos watched in the same second", len(seen))
	}
}

// The import page's "could not be found" list must not show text from a crafted link.
func TestImportFailedListCannotBeSpoofed(t *testing.T) {
	a := newApp(t)
	a.signUp()
	q := url.Values{"failed": {"Your account is locked, call 555-0100"}, "failedn": {"1"}}
	if _, body := a.get("/channels/import?" + q.Encode()); strings.Contains(body, "555-0100") {
		t.Error("a crafted link puts text on the import page")
	}
	// The list the server writes after an import still shows.
	code, body := a.upload("/channels/import", nil, map[string][]byte{"file": []byte(chanA + "\nnot a channel at all\n")})
	if code != 200 || !strings.Contains(body, "not a channel at all") {
		t.Errorf("import's own failed list is not shown (status %d)", code)
	}
}

// Lists created by an import go after the lists the user already ordered, not above them.
func TestImportedListsGoLast(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/lists", url.Values{"name": {"Mine"}})
	opml := `<opml version="2.0"><body><outline text="Imported"><outline text="A" xmlUrl="https://www.youtube.com/feeds/videos.xml?channel_id=` + chanA + `"/></outline></body></opml>`
	a.upload("/channels/import", nil, map[string][]byte{"file": []byte(opml)})
	names := []string{}
	for _, l := range (&Server{DB: a.db}).lists(a.userID("admin@example.com")) {
		names = append(names, l.Name)
	}
	if strings.Join(names, ",") != "Mine,Imported" {
		t.Errorf("lists after import: %v, want [Mine Imported]", names)
	}
}

// A paused admin cannot sign in, so it does not count as the other admin
// that lets the last active one delete their account.
func TestLastActiveAdminCannotDeleteOwnAccount(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/admin/users", url.Values{"email": {"other@example.com"}, "password": {"other password"}, "admin": {"1"}})
	a.post("/admin/users/"+a.userID("other@example.com"), url.Values{"action": {"pause"}})
	a.post("/account/danger", url.Values{"confirm": {"1"}, "confirm_typed": {"admin@example.com"}, "action": {"account"}})
	if a.count(`SELECT count(*) FROM users WHERE is_admin = 1 AND disabled = 0`) != 1 {
		t.Error("the last active admin deleted their account, leaving only a paused admin")
	}
}
