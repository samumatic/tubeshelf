package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"
)

// Small removals act at once. app.js gets the removed rows back, and its Undo button posts them to
// the restore address as they were. Without JavaScript they just act.

// watchRow is one video's place in the history.
type watchRow struct {
	ID       string  `json:"id"`
	Progress float64 `json:"progress"`
	Watched  bool    `json:"watched"`
	Updated  int64   `json:"updated"`
}

// laterRow is one video's place in Watch later.
type laterRow struct {
	ID    string `json:"id"`
	Added int64  `json:"added"`
}

// removed answers a removal: the rows and where to restore them for app.js, else a message on the page.
func removed[T any](w http.ResponseWriter, r *http.Request, page, msg, restore string, rows []T) {
	if isFetch(r) {
		writeJSON(w, http.StatusOK, M{"message": msg, "restore": restore, "rows": rows})
		return
	}
	ok(w, r, page, msg)
}

// forget removes one video from the user's history (its progress and watched mark go with it).
func (s *Server) forget(w http.ResponseWriter, r *http.Request) {
	rows := []watchRow{}
	res, err := s.DB.Query(`DELETE FROM watch_state WHERE user_id = ? AND video_id = ? RETURNING video_id, progress, watched, updated_at`,
		s.user(r).ID, r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer res.Close()
	for res.Next() {
		var v watchRow
		if err = res.Scan(&v.ID, &v.Progress, &v.Watched, &v.Updated); err != nil {
			break
		}
		rows = append(rows, v)
	}
	if err = errors.Join(err, res.Err()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	removed(w, r, "/history", "Removed from your history", "/history/restore", rows)
}

// clearWatchedLater takes every watched video off Watch later.
func (s *Server) clearWatchedLater(w http.ResponseWriter, r *http.Request) {
	u := s.user(r)
	rows := []laterRow{}
	res, err := s.DB.Query(`DELETE FROM watch_later WHERE user_id = ? AND video_id IN
		(SELECT video_id FROM watch_state WHERE user_id = ? AND watched = 1) RETURNING video_id, added_at`, u.ID, u.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer res.Close()
	for res.Next() {
		var v laterRow
		if err = res.Scan(&v.ID, &v.Added); err != nil {
			break
		}
		rows = append(rows, v)
	}
	if err = errors.Join(err, res.Err()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	removed(w, r, "/later", fmt.Sprintf("Removed %d watched %s", len(rows), plural(len(rows), "video", "videos")), "/later/restore", rows)
}

// restoreHistory puts back what forget removed. A video played again since then keeps its newer state.
func (s *Server) restoreHistory(w http.ResponseWriter, r *http.Request) {
	restore(s, w, r, func(v watchRow) (string, []any, bool) {
		valid := reVideoID.MatchString(v.ID) && v.Progress >= 0 && !math.IsInf(v.Progress, 0) && pastTime(v.Updated)
		return `INSERT INTO watch_state (user_id, video_id, progress, watched, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			[]any{s.user(r).ID, v.ID, v.Progress, v.Watched, v.Updated}, valid
	})
}

// restoreLater puts back what clearWatchedLater removed, each at its old place in the queue.
func (s *Server) restoreLater(w http.ResponseWriter, r *http.Request) {
	restore(s, w, r, func(v laterRow) (string, []any, bool) {
		return `INSERT INTO watch_later (user_id, video_id, added_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			[]any{s.user(r).ID, v.ID, v.Added}, reVideoID.MatchString(v.ID) && pastTime(v.Added)
	})
}

// pastTime reports a time that a stored row can have; one in the future would stay on top for good.
func pastTime(t int64) bool { return t >= 0 && t <= time.Now().Unix()+60 }

// restore runs one insert for each row in the form's rows field: all of them, or none if one is not valid.
func restore[T any](s *Server, w http.ResponseWriter, r *http.Request, insert func(T) (string, []any, bool)) {
	var rows []T
	if json.Unmarshal([]byte(r.FormValue("rows")), &rows) != nil {
		http.Error(w, "nothing to restore", http.StatusBadRequest)
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	for _, row := range rows {
		query, args, valid := insert(row)
		if !valid {
			http.Error(w, "cannot restore that", http.StatusBadRequest)
			return
		}
		if _, err := tx.Exec(query, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
