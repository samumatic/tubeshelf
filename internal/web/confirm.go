package web

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
)

// Removing something follows one rule by risk:
//
//   - Undo: small and easy to put back. It just happens, and a snack offers Undo (undo.go).
//   - Ask once: loses something the person chose. One question, whose button repeats the action.
//   - Type to confirm: wipes a whole account or library. The person types an email address first.
//
// This table holds the words of the last two, for the dialog (app.js) and for the page that replaces
// it without JavaScript alike.
type confirmation struct {
	Title  string // a question; %s takes the name of what goes
	Detail string // one line on what is lost
	Button string // the action again, as a verb
	Typed  bool   // the Type to confirm level
	Export bool   // offers the subscriptions export first
}

var confirmations = map[string]confirmation{
	// Ask once.
	"unsubscribe":       {Title: "Unsubscribe from %s?", Detail: "Its videos leave your feed and it leaves your lists.", Button: "Unsubscribe"},
	"delete-list":       {Title: "Delete the list “%s”?", Detail: "Its channels stay subscribed.", Button: "Delete list"},
	"delete-key":        {Title: "Delete the API key “%s”?", Detail: "Scripts using it stop working.", Button: "Delete key"},
	"delete-provider":   {Title: "Delete the login provider “%s”?", Detail: "People who only sign in through it lose access.", Button: "Delete provider"},
	"clear-history":     {Title: "Clear your watch history?", Detail: "Forgets what you played, progress and watched marks. This cannot be undone.", Button: "Clear history"},
	"remove-channel":    {Title: "Remove %s for everyone?", Detail: "Everyone here stops following it, and its videos are deleted.", Button: "Remove channel"},
	"sign-everyone-out": {Title: "Sign everyone else out?", Detail: "Every other session ends, on every account. Nothing is deleted.", Button: "Sign everyone out"},
	"delete-all-keys":   {Title: "Delete every API key?", Detail: "Yours included. Scripts and apps using one stop working until someone makes a new key.", Button: "Delete every key"},
	"reset-logo":        {Title: "Use the default logo?", Detail: "Deletes the logo you uploaded.", Button: "Use default logo"},
	"reset-background":  {Title: "Use the default background?", Detail: "Deletes the background you uploaded.", Button: "Use default background"},
	// Type to confirm.
	"delete-subscriptions": {Title: "Delete all subscriptions?", Detail: "Unfollows every channel and deletes your lists. This cannot be undone.", Button: "Delete subscriptions", Typed: true, Export: true},
	"delete-account":       {Title: "Delete your account?", Detail: "Removes you, your subscriptions, lists and history. This cannot be undone.", Button: "Delete account", Typed: true},
	"delete-user":          {Title: "Delete %s?", Detail: "Removes the account and all of its subscriptions, lists and history. This cannot be undone.", Button: "Delete user", Typed: true},
}

// question is a confirmation filled in for one thing.
type question struct {
	confirmation
	Expect string // what to type, for the Type to confirm level
}

// ask fills in an action's words. An action on the Type to confirm level takes the text to type
// first; the rest of args goes into the title.
func ask(action string, args ...string) (question, error) {
	c, ok := confirmations[action]
	if !ok {
		return question{}, fmt.Errorf("no confirmation called %q", action)
	}
	q := question{confirmation: c}
	if c.Typed {
		if len(args) == 0 || args[0] == "" {
			return q, fmt.Errorf("confirmation %q needs the text to type", action)
		}
		q.Expect, args = args[0], args[1:]
	}
	if len(args) != strings.Count(c.Title, "%s") {
		return q, fmt.Errorf("confirmation %q: %d names for the title %q", action, len(args), c.Title)
	}
	names := make([]any, len(args))
	for i, a := range args {
		names[i] = a
	}
	q.Title = fmt.Sprintf(c.Title, names...)
	return q, nil
}

// confirmAttrs is the template function "confirm": the attributes that make a button open the dialog.
func confirmAttrs(action string, args ...string) (template.HTMLAttr, error) {
	q, err := ask(action, args...)
	if err != nil {
		return "", err
	}
	attrs := [][2]string{{"data-confirm", q.Title}, {"data-confirm-detail", q.Detail}, {"data-confirm-button", q.Button}}
	if q.Typed {
		attrs = append(attrs, [2]string{"data-confirm-type", q.Expect})
	}
	if q.Export {
		attrs = append(attrs, [2]string{"data-confirm-export", "1"})
	}
	var b strings.Builder
	for _, a := range attrs {
		fmt.Fprintf(&b, ` %s="%s"`, a[0], template.HTMLEscapeString(a[1]))
	}
	return template.HTMLAttr(b.String()), nil
}

// Fields the dialog and the confirm page add to the form they confirm.
const (
	confirmField = "confirm"
	typedField   = "confirm_typed"
	backField    = "confirm_back" // where the confirm page was opened from; its own address has no page
)

// confirmed reports whether the person said yes to action, and typed the right text where that is
// asked for. If not, it answers with a page that asks and then sends the same form again, and the
// caller stops. args are those of ask.
func (s *Server) confirmed(w http.ResponseWriter, r *http.Request, page, action string, args ...string) bool {
	q, err := ask(action, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return false
	}
	yes, typed := r.FormValue(confirmField) == "1", strings.TrimSpace(r.FormValue(typedField))
	if yes && (!q.Typed || strings.EqualFold(typed, q.Expect)) {
		return true
	}
	form := url.Values{}
	for k, v := range r.PostForm {
		if k != confirmField && k != typedField && k != backField {
			form[k] = v
		}
	}
	data := M{"Q": q, "Action": r.URL.Path, "Form": form, "Back": backTo(r, page).RequestURI(),
		"ConfirmField": confirmField, "TypedField": typedField, "BackField": backField}
	if yes {
		data["Err"] = "That does not match. Type " + q.Expect + " to confirm."
	}
	s.render(w, r, "confirm", data)
	return false
}
