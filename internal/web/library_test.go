package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const form = "application/x-www-form-urlencoded"

// newList makes a list the way the app does and returns its id.
func (a *app) newList(name string) int {
	a.t.Helper()
	a.post("/lists", url.Values{"name": {name}})
	return a.count(`SELECT coalesce(max(id), 0) FROM lists WHERE name = ?`, name)
}

func TestLibraryRedirects(t *testing.T) {
	a := newApp(t)
	a.signUp()
	c := a.noFollow()
	for from, to := range map[string]string{
		"/channels": "/library", "/channels?sort=videos&list=none": "/library?sort=videos&list=none",
		"/lists": "/library/lists", "/lists?x=1": "/library/lists?x=1",
		"/channels/import": "/library/import", "/channels/import?failed=a": "/library/import?failed=a",
	} {
		res, err := c.Get(a.url + from)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got := res.Header.Get("Location"); res.StatusCode != http.StatusMovedPermanently || got != to {
			t.Errorf("%s: %d to %q, want 301 to %q", from, res.StatusCode, got, to)
		}
	}
}

func TestLibraryChannels(t *testing.T) {
	a := newApp(t)
	a.signUpTwo()
	if _, body := a.get("/library"); strings.Contains(body, `class="lists-button"`) {
		t.Error("a Lists cell without any list")
	}
	music, talks := a.newList("Music"), a.newList("Talks")
	a.newList("Empty")
	for _, l := range []int{talks, music} {
		a.post(fmt.Sprintf("/lists/%d/channels", l), url.Values{"channel": {chanA}, "on": {"1"}})
	}
	_, body := a.get("/library")
	if !strings.Contains(body, `<span class="names">Music, Talks</span>`) || !strings.Contains(body, `<span class="names none">Add to list</span>`) {
		t.Error("the rows do not name their lists in order")
	}
	if nav := sidebarOf(t, body); strings.Contains(nav, "Music") || !strings.Contains(nav, `href="/library" aria-current="page"`) {
		t.Error("the sidebar names lists, or Library is not lit")
	}

	rowA, rowB := `data-filter-text="Chan A"`, `data-filter-text="Chan B"`
	for q, want := range map[string][2]bool{
		"": {true, true}, "?list=none": {false, true}, fmt.Sprintf("?list=%d", music): {true, false},
		"?list=999": {true, true}, "?list=x": {true, true},
	} {
		if _, body := a.get("/library" + q); strings.Contains(body, rowA) != want[0] || strings.Contains(body, rowB) != want[1] {
			t.Errorf("filter %q does not show the channels %v", q, want)
		}
	}
	// Sorting keeps the filter, and an empty result is not "No channels yet".
	if _, body := a.get("/library?list=none&sort=videos"); !strings.Contains(body, `href="?list=none&amp;sort=updated"`) {
		t.Error("the sort links drop the filter")
	}
	if _, body := a.get(fmt.Sprintf("/library?list=%d", music+2)); !strings.Contains(body, "No channels in “Empty”") || strings.Contains(body, "No channels yet") {
		t.Error("an empty list's filter has the wrong message")
	}
}

func TestListPage(t *testing.T) {
	a := newApp(t)
	a.signUpTwo()
	_, body := a.post("/lists", url.Values{"name": {"Music"}})
	music := a.count(`SELECT id FROM lists`)
	page := fmt.Sprintf("/lists/%d", music)
	if !strings.Contains(body, "Created “Music”") || !strings.Contains(body, `id="members"`) {
		t.Error("creating a list does not open its page")
	}

	// Only channels the user follows are added; one already in the list does not count again.
	const other = "UCcccccccccccccccccccccc"
	a.db.Exec(`INSERT INTO channels (id, title) VALUES (?, 'Not followed')`, other)
	members := func() int { return a.count(`SELECT count(*) FROM list_channels WHERE list_id = ?`, music) }
	if _, body := a.post(page+"/channels/add", url.Values{"channel": {chanA, other, "nope", chanA}}); !strings.Contains(body, "Added 1 channel.") || members() != 1 {
		t.Errorf("bulk add with a channel not followed: %d members", members())
	}
	if _, body := a.post(page+"/channels/add", url.Values{"channel": {chanA, chanB}}); !strings.Contains(body, "Added 1 channel.") || members() != 2 {
		t.Errorf("bulk add of both: %d members", members())
	}
	if _, body := a.post(page+"/channels/add", nil); !strings.Contains(body, "No channel was added") {
		t.Error("adding nothing says nothing")
	}
	if _, body := a.get(page); !strings.Contains(body, "2 channels") || !strings.Contains(body, "Every channel you follow is in this list") {
		t.Error("the page does not show the full list")
	}

	// Remove, and Undo.
	_, body = a.post(page+"/channels/remove", url.Values{"channel": {chanB}})
	if members() != 1 || !strings.Contains(body, "Removed from “Music”") {
		t.Errorf("remove: %d members, %s", members(), body)
	}
	if code, _ := a.post(page+"/channels/restore", url.Values{"rows": {`[{"id":"` + chanB + `"},{"id":"` + other + `"}]`}}); code != http.StatusNoContent || members() != 2 {
		t.Errorf("undo: status %d, %d members", code, members())
	}

	// Deleting from the list's page leads to the Lists tab, not back to a page that is gone.
	code, _, body := a.do(http.MethodPost, page+"/delete", "confirm=1", "Content-Type", form, "Referer", a.url+page)
	if code != http.StatusOK || !strings.Contains(body, "List deleted") || !strings.Contains(body, "No lists yet") {
		t.Errorf("after deleting: status %d", code)
	}
}

func TestListPageIsPrivate(t *testing.T) {
	a := newApp(t)
	a.signUp()
	page := fmt.Sprintf("/lists/%d", a.newList("Secret plans"))
	a.post(page+"/channels", url.Values{"channel": {chanA}, "on": {"1"}})
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "password": {"kim password"}})
	kim := a.as("kim@example.com", "kim password")
	a.db.Exec(`INSERT INTO subscriptions (user_id, channel_id, added_at) VALUES (?, ?, 0)`, a.userID("kim@example.com"), chanA)
	for _, p := range []string{page, "/lists/999", "/lists/x"} {
		if code, body := kim.get(p); code != http.StatusNotFound || strings.Contains(body, "Secret plans") {
			t.Errorf("%s: status %d for another user, want 404", p, code)
		}
	}
	for path, f := range map[string]url.Values{
		"/channels/add": {"channel": {chanA}}, "/channels/remove": {"channel": {chanA}}, "/channels/restore": {"rows": {`[{"id":"` + chanA + `"}]`}},
	} {
		if code, _ := kim.post(page+path, f); code != http.StatusNotFound {
			t.Errorf("%s: status %d for another user, want 404", path, code)
		}
	}
	if a.count(`SELECT count(*) FROM list_channels`) != 1 {
		t.Error("another user changed the list")
	}
}

func TestListOrder(t *testing.T) {
	a := newApp(t)
	a.signUp()
	one, two, three := a.newList("One"), a.newList("Two"), a.newList("Three")
	a.post("/admin/users", url.Values{"email": {"kim@example.com"}, "password": {"kim password"}})
	foreign := a.as("kim@example.com", "kim password").newList("Foreign")
	me := a.userID("admin@example.com")
	names := func() (out string) {
		for _, l := range (&Server{DB: a.db}).lists(me) {
			out += l.Name + " "
		}
		return out
	}
	order := func(ids ...int) int {
		f := url.Values{}
		for _, id := range ids {
			f.Add("id", fmt.Sprint(id))
		}
		code, _ := a.post("/lists/order", f)
		return code
	}
	if code := order(three, one, two); code != http.StatusNoContent || names() != "Three One Two " {
		t.Errorf("order: status %d, %s", code, names())
	}
	for _, bad := range [][]int{{two, foreign, one, three}, {two, two, one, three}, {}, {0}} {
		if code := order(bad...); code != http.StatusBadRequest || names() != "Three One Two " {
			t.Errorf("order %v: status %d, %s", bad, code, names())
		}
	}
	// A list made meanwhile in another tab stays, at the end.
	if code := order(two, three); code != http.StatusNoContent || names() != "Two Three One " {
		t.Errorf("partial order: status %d, %s", code, names())
	}
}
