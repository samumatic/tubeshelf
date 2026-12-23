package web

import (
	"io/fs"
	"regexp"
	"testing"
)

// The dialog's red button repeats the action; without its own words it would say "Delete" for an Unsubscribe.
func TestConfirmButtonsNameTheirAction(t *testing.T) {
	tag := regexp.MustCompile(`<button[^>]*\sdata-confirm="[^>]*>`)
	verb := regexp.MustCompile(`data-confirm-button="[^"]+"`)
	names, _ := fs.Glob(templateFS, "templates/*.html")
	seen := 0
	for _, n := range names {
		src, _ := fs.ReadFile(templateFS, n)
		for _, b := range tag.FindAllString(string(src), -1) {
			seen++
			if !verb.MatchString(b) {
				t.Errorf("%s: no data-confirm-button in %s", n, b)
			}
		}
	}
	if seen == 0 {
		t.Error("found no data-confirm button; does the pattern still match?")
	}
}
