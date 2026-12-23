package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/tubeshelf/internal/db"
)

const pageSize = 48

var reVideoID = regexp.MustCompile(`^[\w-]{11}$`)

type Video struct {
	ID        string
	Title     string
	ChannelID string
	Channel   string
	HasAvatar bool
	Published int64
	Kind      string
	Duration  int64
	Members   bool
	Progress  float64
	Watched   bool
	Later     bool
	SeenAt    int64 // when the user last played or marked it
}

// Cursor identifies this video's position in the newest-first feed order.
func (v Video) Cursor() string { return fmt.Sprintf("%d_%s", v.Published, v.ID) }

// DayGroup is a run of feed videos published on the same day.
type DayGroup struct {
	Label  string // empty when the previous page already showed this heading
	Videos []Video
}

// dayLabel names the day of a timestamp relative to now.
func dayLabel(ts int64, now time.Time) string {
	t := time.Unix(ts, 0).In(now.Location())
	y, m, d := now.Date()
	// Calendar days, counted in UTC so a 23- or 25-hour day (DST) still counts as one.
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	switch days := int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Sub(day).Hours() / 24); {
	case days < 0:
		return "Upcoming"
	case days == 0:
		return "Today"
	case days == 1:
		return "Yesterday"
	case days < 7:
		return t.Weekday().String()
	case t.Year() == now.Year():
		return t.Format("2 January")
	}
	return t.Format("2 January 2006")
}

// groupByDay splits videos (already sorted by time) into day groups. prev is
// the label the previous page ended with, so a day that continues across
// pages gets no second heading.
func groupByDay(vids []Video, now time.Time, prev string) []DayGroup {
	return groupBy(vids, func(ts int64) string { return dayLabel(ts, now) }, prev)
}

// periodLabel names a coarser bucket than a day: this week, last week, then months.
func periodLabel(ts int64, now time.Time) string {
	switch l := dayLabel(ts, now); l {
	case "Upcoming", "Today", "Yesterday":
		return l
	}
	t := time.Unix(ts, 0).In(now.Location())
	y, m, d := now.Date()
	days := int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Sub(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)).Hours() / 24)
	switch {
	case days < 7:
		return "This week"
	case days < 14:
		return "Last week"
	case t.Year() == now.Year():
		return t.Format("January")
	}
	return t.Format("January 2006")
}

// feedLabeler picks day headings, or weeks and months when most days hold
// only a video or two: a heading per video would leave the grid mostly empty.
func feedLabeler(vids []Video, now time.Time) func(int64) string {
	days := map[string]bool{}
	for _, v := range vids {
		days[dayLabel(v.Published, now)] = true
	}
	if len(days) > 0 && len(vids) < 3*len(days) {
		return func(ts int64) string { return periodLabel(ts, now) }
	}
	return func(ts int64) string { return dayLabel(ts, now) }
}

func groupBy(vids []Video, labelOf func(int64) string, prev string) []DayGroup {
	var out []DayGroup
	for _, v := range vids {
		label := labelOf(v.Published)
		if n := len(out); n > 0 && (out[n-1].Label == label || (out[n-1].Label == "" && label == prev)) {
			out[n-1].Videos = append(out[n-1].Videos, v)
			continue
		}
		g := DayGroup{Label: label, Videos: []Video{v}}
		if len(out) == 0 && label == prev {
			g.Label = ""
		}
		out = append(out, g)
	}
	return out
}

type List struct {
	ID       int64
	Name     string
	Channels int
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

const videoCols = `v.id, v.title, v.channel_id, coalesce(c.title, v.channel_title), v.published_at, v.kind,
	coalesce(v.duration_seconds, 0), v.members_only, coalesce(ws.progress, 0), coalesce(ws.watched, 0), wl.video_id IS NOT NULL,
	coalesce(c.thumbnail LIKE 'https://%', 0), coalesce(ws.updated_at, 0)`

// videoJoins needs the user id twice.
const videoJoins = ` LEFT JOIN channels c ON c.id = v.channel_id
	LEFT JOIN watch_state ws ON ws.user_id = ? AND ws.video_id = v.id
	LEFT JOIN watch_later wl ON wl.user_id = ? AND wl.video_id = v.id `

func (s *Server) videos(query string, args ...any) ([]Video, error) {
	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Video
	for rows.Next() {
		var v Video
		if err := rows.Scan(&v.ID, &v.Title, &v.ChannelID, &v.Channel, &v.Published, &v.Kind,
			&v.Duration, &v.Members, &v.Progress, &v.Watched, &v.Later, &v.HasAvatar, &v.SeenAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Server) lists(userID string) []List {
	rows, err := s.DB.Query(`SELECT id, name, (SELECT count(*) FROM list_channels WHERE list_id = lists.id)
		FROM lists WHERE user_id = ? ORDER BY position, name COLLATE NOCASE`, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []List
	for rows.Next() {
		var l List
		if rows.Scan(&l.ID, &l.Name, &l.Channels) == nil {
			out = append(out, l)
		}
	}
	return out
}

// feedScope is what a feed page is about, before the viewer's filters: a
// search, a channel or a list. The where clauses go with videoCols/videoJoins.
func feedScope(userID string, q map[string]string) ([]string, []any) {
	where, args := []string{"1=1"}, []any{}
	if v := q["q"]; v != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(v) + "%"
		where = append(where, `(v.title LIKE ? ESCAPE '\' OR c.title LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	if v := q["channel"]; v != "" {
		where = append(where, "v.channel_id = ?")
		args = append(args, v)
	} else if v := q["list"]; v != "" {
		where = append(where, "v.channel_id IN (SELECT lc.channel_id FROM list_channels lc JOIN lists l ON l.id = lc.list_id WHERE l.id = ? AND l.user_id = ?)")
		args = append(args, v, userID)
	}
	return where, args
}

// Channel pages split a channel's videos into tabs instead of hiding kinds.
var channelTabKinds = map[string]string{
	"videos": "v.kind NOT IN ('short', 'live', 'upcoming')",
	"shorts": "v.kind = 'short'",
	"live":   "v.kind IN ('live', 'upcoming')",
}

// channelTab is the tab a channel page shows: the saved choice, Videos if unknown.
func channelTab(set map[string]string) string {
	if _, ok := channelTabKinds[set["channel_tab"]]; ok {
		return set["channel_tab"]
	}
	return "videos"
}

// kindFilters are the viewer's "show in the feed" choices. On a channel page the
// tab picks the kind, so only members-only and watched still apply.
func kindFilters(set map[string]string, q map[string]string) []string {
	var where []string
	if q["channel"] != "" {
		where = append(where, channelTabKinds[channelTab(set)])
	} else {
		if set["hide_shorts"] == "1" {
			where = append(where, "v.kind != 'short'")
		}
		if set["hide_live"] == "1" {
			where = append(where, "v.kind NOT IN ('live', 'upcoming')")
		}
	}
	if set["hide_members"] == "1" {
		where = append(where, "v.members_only = 0")
	}
	if set["hide_watched"] == "1" {
		where = append(where, "coalesce(ws.watched, 0) = 0")
	}
	return where
}

// feedVideos returns one page of the user's feed plus the cursor of the next page.
func (s *Server) feedVideos(userID string, set map[string]string, q map[string]string, limit int) ([]Video, string, error) {
	where, scopeArgs := feedScope(userID, q)
	where = append(where, kindFilters(set, q)...)
	args := append([]any{userID, userID, userID}, scopeArgs...)
	cmp, order := "<", "DESC"
	if set["sort"] == "oldest" {
		cmp, order = ">", "ASC"
	}
	if ts, id, found := strings.Cut(q["before"], "_"); found {
		where = append(where, "(v.published_at, v.id) "+cmp+" (?, ?)")
		n, _ := strconv.ParseInt(ts, 10, 64)
		args = append(args, n, id)
	}
	args = append(args, limit+1)
	vids, err := s.videos(`SELECT `+videoCols+` FROM videos v
		JOIN subscriptions sub ON sub.channel_id = v.channel_id AND sub.user_id = ?`+videoJoins+`
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY v.published_at `+order+`, v.id `+order+` LIMIT ?`, args...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(vids) > limit {
		vids = vids[:limit]
		next = vids[limit-1].Cursor()
	}
	return vids, next, nil
}

// feedKind is one "show in the feed" choice in the View menu, with how many
// videos of that kind the page holds before the viewer's filters.
type feedKind struct {
	Key, Label, Hidden string // Hidden is the wording in the "… hidden" note
	N                  int
	Shown              bool
}

// feedKinds counts each kind within what the page is about (and, on a channel,
// within its tab), so the View menu and the hidden note give the page's own numbers.
func (s *Server) feedKinds(userID string, set map[string]string, q map[string]string) []feedKind {
	where, scopeArgs := feedScope(userID, q)
	if q["channel"] != "" {
		where = append(where, channelTabKinds[channelTab(set)])
	}
	var shorts, live, members, watched int
	s.DB.QueryRow(`SELECT coalesce(sum(v.kind = 'short'), 0), coalesce(sum(v.kind IN ('live', 'upcoming')), 0),
		coalesce(sum(v.members_only = 1), 0), coalesce(sum(coalesce(ws.watched, 0) = 1), 0) FROM videos v
		JOIN subscriptions sub ON sub.channel_id = v.channel_id AND sub.user_id = ?
		LEFT JOIN channels c ON c.id = v.channel_id
		LEFT JOIN watch_state ws ON ws.user_id = ? AND ws.video_id = v.id
		WHERE `+strings.Join(where, " AND "), append([]any{userID, userID}, scopeArgs...)...).Scan(&shorts, &live, &members, &watched)
	kinds := []feedKind{
		{Key: "hide_shorts", Label: "Shorts", Hidden: "Shorts", N: shorts},
		{Key: "hide_live", Label: "Live and premieres", Hidden: "live", N: live},
		{Key: "hide_members", Label: "Members-only", Hidden: "members-only", N: members},
		{Key: "hide_watched", Label: "Watched", Hidden: "watched", N: watched},
	}
	if q["channel"] != "" {
		kinds = kinds[2:] // the tabs choose Shorts and live
	}
	for i := range kinds {
		kinds[i].Shown = set[kinds[i].Key] != "1"
	}
	return kinds
}

// hiddenNote says what the filters hide on this page, e.g. "150 Shorts and 12 watched hidden",
// and which settings its Show button turns back on. Kinds with nothing to hide are left out.
func hiddenNote(kinds []feedKind) (string, []string) {
	var parts, keys []string
	for _, k := range kinds {
		if !k.Shown && k.N > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", k.N, k.Hidden))
			keys = append(keys, k.Key)
		}
	}
	switch len(parts) {
	case 0:
		return "", nil
	case 1:
		return parts[0] + " hidden", keys
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1] + " hidden", keys
}

// channelTabCount is one of a channel page's tabs.
type channelTabCount struct {
	Key, Label string
	N          int
	On         bool
}

func (s *Server) feedPage(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	set := db.UserSettings(s.DB, u.ID)
	q := map[string]string{}
	for _, k := range []string{"q", "channel", "list", "before"} {
		q[k] = strings.TrimSpace(r.URL.Query().Get(k))
	}
	if q["channel"] != "" {
		q["list"] = "" // a channel page shows that channel, whatever list it came from
	}
	first := q["before"] == "" && r.URL.Query().Get("fragment") != "1"
	data := M{"Set": set, "Search": q["q"], "Q": r.URL.Query(), "Lists": s.lists(u.ID), "ListID": q["list"],
		"ChannelID": q["channel"], "Subs": -1, "Retention": db.Setting(s.DB, "retention_days")}
	if q["channel"] != "" {
		s.channelHead(u.ID, q["channel"], set, data)
	}
	vids, next, err := s.feedVideos(u.ID, set, q, pageSize)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	groups := []DayGroup{{Videos: vids}} // one continuous grid
	// A channel posts about once a day, and search results are few: day headings would leave one video per row.
	if set["group_days"] == "1" && q["channel"] == "" && q["q"] == "" {
		labelOf := feedLabeler(vids, time.Now())
		prev := ""
		if ts, _, found := strings.Cut(q["before"], "_"); found {
			n, _ := strconv.ParseInt(ts, 10, 64)
			prev = labelOf(n)
		}
		groups = groupBy(vids, labelOf, prev)
		// Still a heading every video or two: dates on the cards say enough, keep the grid whole.
		if len(vids) < 3*len(groups) {
			groups = []DayGroup{{Videos: vids}}
		}
	}
	data["Videos"], data["Groups"], data["Next"], data["Ctx"] = vids, groups, next, watchContext(q)
	if first {
		// What the View menu shows, counted for this page, and a note for what it hides.
		kinds := s.feedKinds(u.ID, set, q)
		data["Kinds"] = kinds
		data["HiddenNote"], data["HiddenKeys"] = hiddenNote(kinds)
		// Videos started and not finished come first, on the plain feed only.
		if q["q"] == "" && q["channel"] == "" && q["list"] == "" {
			data["Continue"] = s.continueWatching(u.ID)
		}
	}
	if len(vids) == 0 && q["before"] == "" {
		var subs, pending int
		s.DB.QueryRow(`SELECT count(*), coalesce(sum(c.last_success_at IS NULL AND c.last_error = ''), 0) FROM subscriptions s
			JOIN channels c ON c.id = s.channel_id WHERE s.user_id = ?`, u.ID).Scan(&subs, &pending)
		data["Subs"], data["Pending"] = subs, pending
	}
	s.render(w, r, "feed", data)
}

// channelHead fills in a channel page's header: title, avatar, whether the
// viewer follows it, which of their lists hold it, and its tabs with counts.
func (s *Server) channelHead(userID, channelID string, set map[string]string, data M) {
	var title string
	var avatar, subscribed bool
	s.DB.QueryRow(`SELECT title, coalesce(thumbnail LIKE 'https://%', 0),
		EXISTS (SELECT 1 FROM subscriptions WHERE user_id = ? AND channel_id = c.id)
		FROM channels c WHERE id = ?`, userID, channelID).Scan(&title, &avatar, &subscribed)
	// A saved video's channel can be one the viewer does not follow (any more): offer to subscribe.
	data["ChannelTitle"], data["ChannelAvatar"], data["Subscribed"] = title, avatar, subscribed
	inList := map[int64]bool{}
	if rows, err := s.DB.Query(`SELECT lc.list_id FROM list_channels lc JOIN lists l ON l.id = lc.list_id
		WHERE l.user_id = ? AND lc.channel_id = ?`, userID, channelID); err == nil {
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				inList[id] = true
			}
		}
		rows.Close()
	}
	data["InList"] = inList
	var videos, shorts, live int
	s.DB.QueryRow(`SELECT coalesce(sum(kind NOT IN ('short', 'live', 'upcoming')), 0), coalesce(sum(kind = 'short'), 0),
		coalesce(sum(kind IN ('live', 'upcoming')), 0) FROM videos WHERE channel_id = ?`, channelID).Scan(&videos, &shorts, &live)
	all := []channelTabCount{{"videos", "Videos", videos, false}, {"shorts", "Shorts", shorts, false}, {"live", "Live", live, false}}
	var tabs []channelTabCount
	for _, t := range all {
		if t.N > 0 {
			tabs = append(tabs, t)
		}
	}
	// The saved tab may be one this channel has nothing in: show its first tab instead of an empty page.
	tab := channelTab(set)
	if len(tabs) > 0 && !slices.ContainsFunc(tabs, func(t channelTabCount) bool { return t.Key == tab }) {
		tab = tabs[0].Key
	}
	set["channel_tab"] = tab
	for i := range tabs {
		tabs[i].On = tabs[i].Key == tab
	}
	if len(tabs) > 1 {
		data["ChannelTabs"] = tabs
	}
}

// watchContext is the query a watch link carries from a filtered feed (a list, a
// channel, a search), so Up next keeps to the same videos.
func watchContext(q map[string]string) string {
	v := url.Values{}
	for _, k := range []string{"list", "channel", "q"} {
		if q[k] != "" {
			v.Set(k, q[k])
		}
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// laterQuery lists Watch later as a queue: the first saved plays first.
const laterQuery = `SELECT ` + videoCols + ` FROM watch_later l JOIN videos v ON v.id = l.video_id` + videoJoins + `
	WHERE l.user_id = ? ORDER BY l.added_at, v.id`

func (s *Server) laterVideos(userID string) ([]Video, error) {
	return s.videos(laterQuery, userID, userID, userID)
}

func (s *Server) laterPage(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	vids, err := s.laterVideos(u.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var total int64
	watched := 0
	for _, v := range vids {
		if !v.Watched {
			total += max(v.Duration-int64(v.Progress), 0)
		} else {
			watched++
		}
	}
	s.render(w, r, "later", M{"Videos": vids, "Total": total, "WatchedCount": watched})
}

// watchedLater takes a just-watched video off Watch later, for users who chose so.
func (s *Server) watchedLater(userID, videoID string) {
	if db.UserSettings(s.DB, userID)["later_autoremove"] == "1" {
		s.DB.Exec(`DELETE FROM watch_later WHERE user_id = ? AND video_id = ?`, userID, videoID)
	}
}

// clearWatchedLater takes every watched video off Watch later.
func (s *Server) clearWatchedLater(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	res, err := s.DB.Exec(`DELETE FROM watch_later WHERE user_id = ? AND video_id IN
		(SELECT video_id FROM watch_state WHERE user_id = ? AND watched = 1)`, u.ID, u.ID)
	if err != nil {
		fail(w, r, "/later", err)
		return
	}
	n, _ := res.RowsAffected()
	ok(w, r, "/later", fmt.Sprintf("Removed %d watched %s", n, plural(int(n), "video", "videos")))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (s *Server) historyPage(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	const pageSize = 60
	// The cursor is "<updated_at>_<video id>": videos marked in the same second (a v1 import) all get a page.
	ts, afterID, _ := strings.Cut(r.URL.Query().Get("before"), "_")
	before, _ := strconv.ParseInt(ts, 10, 64)
	if before <= 0 {
		before, afterID = 1<<62, ""
	}
	vids, err := s.videos(`SELECT `+videoCols+` FROM watch_state h JOIN videos v ON v.id = h.video_id`+videoJoins+`
		WHERE h.user_id = ? AND (h.updated_at, h.video_id) < (?, ?) ORDER BY h.updated_at DESC, h.video_id DESC LIMIT ?`,
		u.ID, u.ID, u.ID, before, afterID, pageSize+1)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	next := ""
	if len(vids) > pageSize {
		vids = vids[:pageSize]
		next = fmt.Sprintf("%d_%s", vids[pageSize-1].SeenAt, vids[pageSize-1].ID)
	}
	// Grouped by when it was watched, not when it was published; a later page continues the day it started in.
	now := time.Now()
	prev := ""
	if before < 1<<62 {
		prev = dayLabel(before, now)
	}
	var groups []DayGroup
	for _, v := range vids {
		label := dayLabel(v.SeenAt, now)
		if n := len(groups); n > 0 && groups[n-1].Label == label {
			groups[n-1].Videos = append(groups[n-1].Videos, v)
			continue
		}
		g := DayGroup{Label: label, Videos: []Video{v}}
		if len(groups) == 0 && label == prev {
			g.Label = ""
		}
		groups = append(groups, g)
	}
	s.render(w, r, "history", M{"Videos": vids, "Groups": groups, "Next": next, "Q": r.URL.Query()})
}

// forget removes one video from the user's history (its progress and watched mark go with it).
func (s *Server) forget(w http.ResponseWriter, r *http.Request) {
	s.DB.Exec(`DELETE FROM watch_state WHERE user_id = ? AND video_id = ?`, s.user(r).ID, r.PathValue("id"))
	ok(w, r, "/history", "Removed from your history.")
}

func (s *Server) clearHistory(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("confirm") != "1" {
		fail(w, r, "/history", errors.New("tick the box to confirm first"))
		return
	}
	s.wipeHistory(w, r, "/history")
}

// wipeHistory forgets everything the user played. History and the Profile danger zone share it.
func (s *Server) wipeHistory(w http.ResponseWriter, r *http.Request, page string) {
	res, err := s.DB.Exec(`DELETE FROM watch_state WHERE user_id = ?`, s.user(r).ID)
	if err != nil {
		fail(w, r, page, err)
		return
	}
	n, _ := res.RowsAffected()
	ok(w, r, page, fmt.Sprintf("Cleared %d %s from your history.", n, plural(int(n), "video", "videos")))
}

// continueWatching lists videos started recently and not finished: the feed's first row.
func (s *Server) continueWatching(userID string) []Video {
	vids, _ := s.videos(`SELECT `+videoCols+` FROM watch_state h JOIN videos v ON v.id = h.video_id`+videoJoins+`
		WHERE h.user_id = ? AND h.watched = 0 AND h.progress > 30 AND h.updated_at > ?
		ORDER BY h.updated_at DESC LIMIT 4`, userID, userID, userID, time.Now().Add(-14*24*time.Hour).Unix())
	return vids
}

// continues names what Up next goes on with, for a watch page opened with these feed filters.
func (s *Server) continues(userID string, q map[string]string) string {
	if q["q"] != "" {
		return "search"
	}
	if q["channel"] != "" {
		var title string
		if s.DB.QueryRow(`SELECT title FROM channels WHERE id = ?`, q["channel"]).Scan(&title); title != "" {
			return title
		}
	} else if q["list"] != "" {
		for _, l := range s.lists(userID) {
			if strconv.FormatInt(l.ID, 10) == q["list"] {
				return l.Name
			}
		}
	}
	return "your feed"
}

func (s *Server) watchPage(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	id := r.PathValue("id")
	if !reVideoID.MatchString(id) {
		s.notFound(w, r)
		return
	}
	vids, err := s.videos(`SELECT `+videoCols+` FROM videos v`+videoJoins+` WHERE v.id = ?`, u.ID, u.ID, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Any valid id can be played, also one that is not in the database.
	v := Video{ID: id, Title: "Video"}
	if len(vids) > 0 {
		v = vids[0]
	}
	var description string
	s.DB.QueryRow(`SELECT description FROM videos WHERE id = ?`, id).Scan(&description)
	set := db.UserSettings(s.DB, u.ID)
	start := 0
	// Resume, unless the video was finished or barely started.
	if !v.Watched && v.Progress > 10 && (v.Duration == 0 || v.Progress < float64(v.Duration)-10) {
		start = int(v.Progress)
	}
	// Up next continues where the video was opened: Watch later's queue, or the same list, channel or search.
	var next []Video
	ctx, continues := "", "Watch later"
	if r.URL.Query().Get("from") == "later" {
		ctx = "?from=later"
		queue, _ := s.laterVideos(u.ID)
		for i, q := range queue {
			if q.ID == id {
				queue = queue[i+1:]
				break
			}
		}
		for _, q := range queue {
			if q.ID != id && !q.Watched && len(next) < 8 {
				next = append(next, q)
			}
		}
	} else {
		fq := map[string]string{"before": v.Cursor()}
		for _, k := range []string{"list", "channel", "q"} {
			fq[k] = strings.TrimSpace(r.URL.Query().Get(k))
		}
		ctx, continues = watchContext(fq), s.continues(u.ID, fq)
		next, _, _ = s.feedVideos(u.ID, set, fq, 8)
	}
	s.render(w, r, "watch", M{"V": v, "Start": start, "Set": set, "UpNext": next, "Continues": continues, "Ctx": ctx, "FromLater": ctx == "?from=later",
		"Description": description})
}

func (s *Server) done(w http.ResponseWriter, r *http.Request) {
	if isFetch(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ok(w, r, "/", "")
}

func (s *Server) setWatched(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !reVideoID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	on := r.FormValue("on") == "1"
	// Unmarking also clears the resume position.
	_, err := s.DB.Exec(`INSERT INTO watch_state (user_id, video_id, watched, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, video_id) DO UPDATE SET watched = excluded.watched, updated_at = excluded.updated_at,
			progress = CASE WHEN excluded.watched = 1 THEN progress ELSE 0 END`,
		s.user(r).ID, id, on, time.Now().Unix())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if on {
		s.watchedLater(s.user(r).ID, id)
	}
	s.done(w, r)
}

func (s *Server) setLater(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !reVideoID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	var err error
	if r.FormValue("on") == "1" {
		_, err = s.DB.Exec(`INSERT INTO watch_later (user_id, video_id, added_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			s.user(r).ID, id, time.Now().Unix())
	} else {
		_, err = s.DB.Exec(`DELETE FROM watch_later WHERE user_id = ? AND video_id = ?`, s.user(r).ID, id)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.done(w, r)
}

// setProgress stores the playback position and marks the video watched once
// the user's threshold is passed.
func (s *Server) setProgress(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	id := r.PathValue("id")
	t, _ := strconv.ParseFloat(r.FormValue("t"), 64)
	d, _ := strconv.ParseFloat(r.FormValue("d"), 64)
	if !reVideoID.MatchString(id) || !(t >= 0) || !(d >= 0) || math.IsInf(t, 0) || math.IsInf(d, 0) {
		http.Error(w, "bad progress", http.StatusBadRequest)
		return
	}
	threshold, _ := strconv.ParseFloat(db.UserSettings(s.DB, u.ID)["watched_percent"], 64)
	if threshold < 25 || threshold > 100 {
		threshold = 90
	}
	watched := d > 0 && (t/d*100 >= threshold || r.FormValue("ended") == "1")
	_, err := s.DB.Exec(`INSERT INTO watch_state (user_id, video_id, progress, watched, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, video_id) DO UPDATE SET progress = excluded.progress, updated_at = excluded.updated_at,
			watched = max(watched, excluded.watched)`, u.ID, id, t, watched, time.Now().Unix())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if watched {
		s.watchedLater(u.ID, id)
	}
	if d > 0 {
		// The player knows the real length; fill it in if enrichment has not.
		s.DB.Exec(`UPDATE videos SET duration_seconds = ? WHERE id = ? AND duration_seconds IS NULL AND kind IN ('video', 'short')`, int(d), id)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"watched": watched})
}
