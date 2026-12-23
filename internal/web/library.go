package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// The Library is one page with two tabs, Channels and Lists, plus a page for each list and one for
// importing.

// listNames are the lists that hold c, in their owner's order, as one line of text. The list named
// by except is left out.
func listNames(c ChannelRow, lists []List, except int64) string {
	var names []string
	for _, l := range lists {
		if c.InList[l.ID] && l.ID != except {
			names = append(names, l.Name)
		}
	}
	return strings.Join(names, ", ")
}

// libraryPage is the Channels tab. ?list= keeps the channels of one list, or with "none" those in no list.
func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	chans, err := s.userChannels(u.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lists, total := s.lists(u.ID), len(chans)
	filter, filterName := "", ""
	switch v := r.URL.Query().Get("list"); v {
	case "":
	case "none":
		filter, filterName = v, "In no list"
		chans = slices.DeleteFunc(chans, func(c ChannelRow) bool { return len(c.InList) > 0 })
	default:
		// Another user's list, or one that is gone, filters nothing.
		if i := slices.IndexFunc(lists, func(l List) bool { return fmt.Sprint(l.ID) == v }); i >= 0 {
			filter, filterName = v, lists[i].Name
			chans = slices.DeleteFunc(chans, func(c ChannelRow) bool { return !c.InList[lists[i].ID] })
		}
	}
	for i := range chans {
		chans[i].Lists = listNames(chans[i], lists, 0)
	}
	sort := r.URL.Query().Get("sort")
	switch sort {
	case "videos":
		slices.SortStableFunc(chans, func(a, b ChannelRow) int { return cmp.Compare(b.Videos, a.Videos) })
	case "updated":
		slices.SortStableFunc(chans, func(a, b ChannelRow) int { return cmp.Compare(b.LastSuccess, a.LastSuccess) })
	default:
		sort = "name"
	}
	q := url.Values{"sort": {sort}} // what the sort and filter links keep
	if filter != "" {
		q.Set("list", filter)
	}
	s.render(w, r, "library", M{"Channels": chans, "Total": total, "Lists": lists, "Suggestions": s.suggestions(u.ID, 12),
		"Typed": r.URL.Query().Get("typed"), "Q": q, "Sort": sort, "Filter": filter, "FilterName": filterName})
}

// listsPage is the Lists tab: a card for each list with its first few channels.
func (s *Server) listsPage(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	chans, err := s.userChannels(u.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lists := s.lists(u.ID)
	faces := map[int64][]ChannelRow{}
	for _, c := range chans {
		for id := range c.InList {
			if len(faces[id]) < 4 {
				faces[id] = append(faces[id], c)
			}
		}
	}
	s.render(w, r, "lists", M{"Total": len(chans), "Lists": lists, "Faces": faces})
}

// ownList finds the list a request names, if it is the user's own.
func (s *Server) ownList(r *http.Request) (List, bool) {
	lists := s.lists(s.user(r).ID)
	i := slices.IndexFunc(lists, func(l List) bool { return fmt.Sprint(l.ID) == r.PathValue("id") })
	if i < 0 {
		return List{}, false
	}
	return lists[i], true
}

func listURL(id int64) string { return fmt.Sprintf("/lists/%d", id) }

// listPage shows the channels in a list, and all others the user follows to add from.
func (s *Server) listPage(w http.ResponseWriter, r *http.Request) {
	list, found := s.ownList(r)
	if !found {
		s.notFound(w, r)
		return
	}
	u := s.user(r)
	chans, err := s.userChannels(u.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lists := s.lists(u.ID)
	for i := range chans {
		chans[i].Lists = listNames(chans[i], lists, list.ID)
	}
	s.render(w, r, "list", M{"List": list, "Channels": chans})
}

// addListChannels puts every ticked channel in the list. Channels the user does not follow are ignored.
func (s *Server) addListChannels(w http.ResponseWriter, r *http.Request) {
	list, found := s.ownList(r)
	if !found {
		http.NotFound(w, r)
		return
	}
	r.ParseForm()
	n, err := s.insertListChannels(s.user(r).ID, list.ID, r.PostForm["channel"])
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if n == 0 {
		fail(w, r, listURL(list.ID), errors.New("No channel was added. Tick the ones you want first"))
		return
	}
	ok(w, r, listURL(list.ID), fmt.Sprintf("Added %d %s.", n, plural(int(n), "channel", "channels")))
}

// insertListChannels adds the channels that the user follows and that are not in the list yet, all or none.
func (s *Server) insertListChannels(userID string, listID int64, channels []string) (added int64, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, ch := range channels {
		res, err := tx.Exec(`INSERT INTO list_channels (list_id, channel_id)
			SELECT ?, channel_id FROM subscriptions WHERE user_id = ? AND channel_id = ? ON CONFLICT DO NOTHING`, listID, userID, ch)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		added += n
	}
	return added, tx.Commit()
}

// listChannelRow is one channel's place in a list, for Undo.
type listChannelRow struct {
	ID string `json:"id"`
}

// removeListChannel takes one channel out of a list; app.js offers Undo.
func (s *Server) removeListChannel(w http.ResponseWriter, r *http.Request) {
	list, found := s.ownList(r)
	if !found {
		http.NotFound(w, r)
		return
	}
	ch := r.FormValue("channel")
	res, err := s.DB.Exec(`DELETE FROM list_channels WHERE list_id = ? AND channel_id = ?`, list.ID, ch)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rows := []listChannelRow{}
	if n, _ := res.RowsAffected(); n > 0 {
		rows = append(rows, listChannelRow{ch})
	}
	removed(w, r, listURL(list.ID), "Removed from “"+list.Name+"”", listURL(list.ID)+"/channels/restore", rows)
}

// restoreListChannels puts back what removeListChannel removed.
func (s *Server) restoreListChannels(w http.ResponseWriter, r *http.Request) {
	list, found := s.ownList(r)
	if !found {
		http.NotFound(w, r)
		return
	}
	restore(s, w, r, func(v listChannelRow) (string, []any, bool) {
		return `INSERT INTO list_channels (list_id, channel_id)
			SELECT ?, channel_id FROM subscriptions WHERE user_id = ? AND channel_id = ? ON CONFLICT DO NOTHING`,
			[]any{list.ID, s.user(r).ID, v.ID}, v.ID != ""
	})
}

// orderLists saves the order the user dragged their lists into: the id field once per list. Lists it
// does not name (made in another tab meanwhile) keep their order after the others.
func (s *Server) orderLists(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	rest := s.lists(s.user(r).ID)
	var order []List
	for _, v := range r.PostForm["id"] {
		id, _ := strconv.ParseInt(v, 10, 64)
		i := slices.IndexFunc(rest, func(l List) bool { return l.ID == id })
		if i < 0 {
			http.Error(w, "not one of your lists, or named twice", http.StatusBadRequest)
			return
		}
		order = append(order, rest[i])
		rest = slices.Delete(rest, i, i+1)
	}
	if len(order) == 0 {
		http.Error(w, "no lists named", http.StatusBadRequest)
		return
	}
	if err := s.saveListOrder(append(order, rest...)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) saveListOrder(lists []List) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for pos, l := range lists {
		if _, err := tx.Exec(`UPDATE lists SET position = ? WHERE id = ?`, pos+1, l.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// toPage redirects to path with a message, for when the page the form was on is not the one to show next.
func toPage(w http.ResponseWriter, r *http.Request, path, msg string) {
	http.Redirect(w, r, path+"?"+signFlash(url.Values{"msg": {msg}}).Encode(), http.StatusSeeOther)
}
