package web

import (
	"slices"
	"strconv"
)

// prefOpt is one choice of a segmented preference.
type prefOpt struct{ Value, Label string }

// pref is one row on the Preferences page and on the admin's Defaults page.
// Kind is "switch" (0 or 1), "choice" (one of Opts) or "percent" (Min to Max).
type pref struct {
	Key, Label, Hint, Kind string
	Opts                   []prefOpt
	Min, Max               int
}

type prefGroup struct {
	Title string
	Items []pref
}

// prefGroups is the one list both pages render, so their wording and coverage cannot drift.
var prefGroups = []prefGroup{
	{"Appearance", []pref{
		{Key: "theme", Label: "Theme", Kind: "choice", Opts: []prefOpt{{"light", "Light"}, {"dark", "Dark"}, {"system", "Match device"}}},
		{Key: "text_size", Label: "Text size", Hint: "Larger suits a TV across the room.", Kind: "choice",
			Opts: []prefOpt{{"normal", "Normal"}, {"large", "Large"}, {"larger", "Larger"}}},
	}},
	{"Feed", []pref{
		{Key: "view", Label: "Layout", Kind: "choice", Opts: []prefOpt{{"grid", "Grid"}, {"list", "List"}}},
		{Key: "sort", Label: "Order", Kind: "choice", Opts: []prefOpt{{"newest", "Newest first"}, {"oldest", "Oldest first"}}},
		{Key: "group_days", Label: "Group by day", Hint: "A heading for each day.", Kind: "switch"},
		{Key: "watched_percent", Label: "Count a video as watched after", Hint: "25 to 100% of its length.", Kind: "percent", Min: 25, Max: 100},
	}},
	{"Hide from the feed", []pref{
		{Key: "hide_shorts", Label: "Shorts", Kind: "switch"},
		{Key: "hide_live", Label: "Live streams and premieres", Kind: "switch"},
		{Key: "hide_members", Label: "Members-only videos", Kind: "switch"},
		{Key: "hide_watched", Label: "Watched videos", Kind: "switch"},
	}},
	{"Player", []pref{
		{Key: "open_on_youtube", Label: "Play videos in", Hint: "YouTube opens in a new tab.", Kind: "choice",
			Opts: []prefOpt{{"0", "TubeShelf"}, {"1", "YouTube"}}},
		{Key: "sponsorblock", Label: "Skip sponsor segments", Hint: "Uses SponsorBlock.", Kind: "switch"},
		{Key: "autoplay_next", Label: "Play the next video when one ends", Hint: "After a short countdown.", Kind: "switch"},
		{Key: "later_autoremove", Label: "Take videos off Watch later once watched", Kind: "switch"},
		{Key: "click_to_load", Label: "Load YouTube's player only when I press play", Hint: "Nothing is sent to Google before.", Kind: "switch"},
	}},
}

// findPref returns the preference with this key from prefGroups.
func findPref(key string) (pref, bool) {
	for _, g := range prefGroups {
		for _, p := range g.Items {
			if p.Key == key {
				return p, true
			}
		}
	}
	return pref{}, false
}

// valid reports whether v is a value this preference can take.
func (p pref) valid(v string) bool {
	switch p.Kind {
	case "switch":
		return v == "0" || v == "1"
	case "percent":
		n, err := strconv.Atoi(v)
		return err == nil && n >= p.Min && n <= p.Max && strconv.Itoa(n) == v
	default:
		return slices.ContainsFunc(p.Opts, func(o prefOpt) bool { return o.Value == v })
	}
}
