package web

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// signUpTwo adds a second channel with two Shorts and a live stream next to signUp's Chan A
// (one video, one Short, one older video), so counts can tell the channels apart.
func (a *app) signUpTwo() {
	a.t.Helper()
	a.signUp()
	now := time.Now().Unix()
	a.db.Exec(`INSERT INTO channels (id, title) VALUES (?, 'Chan B')`, chanB)
	a.db.Exec(`INSERT INTO subscriptions (user_id, channel_id, added_at) SELECT id, ?, 0 FROM users`, chanB)
	a.db.Exec(`INSERT INTO videos (id, channel_id, title, published_at, kind, duration_seconds) VALUES
		('bshort00001', ?, 'B short one', ?, 'short', 20),
		('bshort00002', ?, 'B short two', ?, 'short', 25),
		('blive000001', ?, 'B live', ?, 'live', NULL)`, chanB, now-70, chanB, now-80, chanB, now-90)
}

func TestHiddenNoteCountsThePage(t *testing.T) {
	a := newApp(t)
	a.signUpTwo()
	if _, body := a.get("/"); !strings.Contains(body, "3 Shorts hidden") {
		t.Errorf("feed note should count all 3 Shorts: %s", between(body, `class="view-tools"`, "</form>"))
	}
	// Search: only the Shorts the search matches.
	if _, body := a.get("/?q=" + url.QueryEscape("B short")); !strings.Contains(body, "2 Shorts hidden") {
		t.Errorf("search note should count its 2 Shorts: %s", between(body, `class="view-tools"`, "</form>"))
	}
	// Show turns the setting back off, and the note goes.
	a.post("/account/preferences", url.Values{"hide_shorts": {"0"}})
	if _, body := a.get("/"); strings.Contains(body, "hidden-note") || !strings.Contains(body, "A short one") {
		t.Error("Shorts still hidden after Show")
	}
	a.post("/account/preferences", url.Values{"hide_shorts": {"1"}, "hide_watched": {"1"}})
	a.db.Exec(`INSERT INTO watch_state (user_id, video_id, watched, updated_at) SELECT id, 'video000001', 1, 0 FROM users`)
	if _, body := a.get("/"); !strings.Contains(body, "3 Shorts and 1 watched hidden") || !strings.Contains(body, "Show all") {
		t.Errorf("two hidden kinds not both named: %s", between(body, `class="view-tools"`, "</form>"))
	}
}

func TestHiddenNoteWording(t *testing.T) {
	for _, c := range []struct {
		kinds []feedKind
		want  string
		keys  int
	}{
		{nil, "", 0},
		{[]feedKind{{Key: "hide_shorts", Hidden: "Shorts", N: 0}}, "", 0}, // nothing to hide: no note
		{[]feedKind{{Key: "hide_shorts", Hidden: "Shorts", N: 4}, {Key: "hide_live", Hidden: "live", N: 2, Shown: true}}, "4 Shorts hidden", 1},
		{[]feedKind{{Key: "hide_shorts", Hidden: "Shorts", N: 4}, {Key: "hide_live", Hidden: "live", N: 2}, {Key: "hide_watched", Hidden: "watched", N: 9}},
			"4 Shorts, 2 live and 9 watched hidden", 3},
	} {
		got, keys := hiddenNote(c.kinds)
		if got != c.want || len(keys) != c.keys {
			t.Errorf("hiddenNote = %q %v, want %q with %d keys", got, keys, c.want, c.keys)
		}
	}
}

func TestChannelTabs(t *testing.T) {
	a := newApp(t)
	a.signUpTwo()
	_, body := a.get("/?channel=" + chanB)
	// Chan B has no regular videos: it opens on its first tab, Shorts, though Shorts are hidden in the feed.
	for _, want := range []string{`value="shorts" aria-current="true"`, "B short one", "B short two", `value="live"`} {
		if !strings.Contains(body, want) {
			t.Errorf("channel B page misses %q", want)
		}
	}
	if strings.Contains(body, `value="videos"`) || strings.Contains(body, "B live</a>") {
		t.Error("channel B shows an empty Videos tab or the live tab's video")
	}
	// Choosing a tab is saved, and leaves the feed's own filters alone.
	a.post("/account/preferences", url.Values{"channel_tab": {"live"}})
	if _, body := a.get("/?channel=" + chanB); !strings.Contains(body, `value="live" aria-current="true"`) || !strings.Contains(body, "B live") || strings.Contains(body, "B short one") {
		t.Error("Live tab not shown after choosing it")
	}
	if _, body := a.get("/"); strings.Contains(body, "B short one") {
		t.Error("choosing a channel tab showed Shorts in the feed")
	}
	// Chan A has no live videos: the saved Live tab falls back to its first tab.
	if _, body := a.get("/?channel=" + chanA); !strings.Contains(body, `value="videos" aria-current="true"`) || !strings.Contains(body, "Older video") {
		t.Error("channel without live videos did not fall back to Videos")
	}
	a.post("/account/preferences", url.Values{"channel_tab": {"bogus"}})
	var v string
	a.db.QueryRow(`SELECT value FROM user_settings WHERE key = 'channel_tab'`).Scan(&v)
	if v != "live" {
		t.Errorf("bogus tab value was saved: %q", v)
	}
}

// A channel page ignores a list in the URL: it used to show the channel in that list, or nothing.
func TestChannelPageIgnoresList(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.db.Exec(`INSERT INTO lists (user_id, name) SELECT id, 'Empty' FROM users`)
	var id string
	a.db.QueryRow(`SELECT id FROM lists`).Scan(&id)
	_, body := a.get("/?channel=" + chanA + "&list=" + id)
	if !strings.Contains(body, "Regular &lt;video&gt;") || strings.Contains(body, "Nothing to show") {
		t.Error("channel page filtered by the list in its URL")
	}
	if strings.Contains(body, `aria-label="Lists"`) {
		t.Error("channel page shows the feed's list tabs")
	}
	if !strings.Contains(body, `id="lists-menu"`) || !strings.Contains(body, `role="menuitemcheckbox" aria-checked="false"`) {
		t.Error("channel page has no Lists menu")
	}
}

func TestSearchHasNoDayHeadings(t *testing.T) {
	a := newApp(t)
	a.signUp()
	now := time.Now().Unix()
	for i, id := range []string{"srch0000001", "srch0000002", "srch0000003", "srch0000004", "srch0000005", "srch0000006"} {
		a.db.Exec(`INSERT INTO videos (id, channel_id, title, published_at) VALUES (?, ?, 'needle', ?)`, id, chanA, now-int64(i)*60)
	}
	if _, body := a.get("/?q=needle"); strings.Contains(body, `<h2 class="day">`) {
		t.Error("search results are grouped by day")
	}
}

// between returns the part of s from start up to end, for short failure messages.
func between(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return "(" + start + " not found)"
	}
	s = s[i:]
	if j := strings.Index(s, end); j >= 0 {
		return s[:j]
	}
	return s
}
