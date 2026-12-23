package web

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"github.com/samumatic/tubeshelf/internal/auth"
)

// section returns the part of body between start and the next end, and fails the test when either is missing.
func section(t *testing.T, body, start, end string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, start)
	if !ok {
		t.Fatalf("page has no %q", start)
	}
	part, _, ok := strings.Cut(rest, end)
	if !ok {
		t.Fatalf("page has no %q after %q", end, start)
	}
	return part
}

func sidebarOf(t *testing.T, body string) string {
	return section(t, body, `<aside class="sidebar">`, `</aside>`)
}

func accountMenuOf(t *testing.T, body string) string {
	return section(t, body, `id="account-menu"`, `action="/logout"`)
}

func phoneBarOf(t *testing.T, body string) string {
	return section(t, body, `<header class="phone-bar">`, `</header>`)
}

func TestSettingsLiveInAccountMenu(t *testing.T) {
	a := newApp(t)
	a.signUp()
	_, body := a.get("/")
	if strings.Contains(sidebarOf(t, body), `href="/settings`) {
		t.Error("the sidebar still links to Settings")
	}
	if menu := accountMenuOf(t, body); !strings.Contains(menu, `href="/settings"`) || !strings.Contains(menu, `href="/settings/profile"`) {
		t.Error("the account menu misses Settings or Profile")
	}
	if _, body := a.get("/library"); strings.Contains(section(t, body, `<main id="main">`, `</main>`), `href="/settings"`) {
		t.Error("the Library page still links to Settings")
	}
	// The overview has the section list beside it, and no link back to itself.
	_, body = a.get("/settings")
	if !strings.Contains(body, `class="settings-nav"`) || strings.Contains(body, `class="settings-back"`) {
		t.Error("/settings is not laid out as the settings area's overview")
	}
	if _, body := a.get("/settings/preferences"); !strings.Contains(body, `class="settings-back"`) {
		t.Error("a settings page has no way back to the overview")
	}
}

func TestPhoneTabs(t *testing.T) {
	a := newApp(t)
	a.signUp()
	for path, want := range map[string]string{
		"/": "/", "/later": "/later", "/history": "/history",
		"/library": "/library", "/channels": "/library", "/lists": "/library", "/channels/import": "/library",
		"/settings": "", "/settings/preferences": "", "/admin": "", "/admin/users": "",
	} {
		_, body := a.get(path)
		nav := section(t, body, `<nav class="phone-nav"`, `</nav>`)
		if want == "" {
			if strings.Contains(nav, "aria-current") {
				t.Errorf("%s lights a phone tab", path)
			}
			continue
		}
		if strings.Count(nav, "aria-current") != 1 || !strings.Contains(nav, `<a href="`+want+`" aria-current="page">`) {
			t.Errorf("%s does not light only the %s tab", path, want)
		}
	}
}

func TestFailingChannelsAlert(t *testing.T) {
	a := newApp(t)
	a.signUp()
	const text = "1 channels keep failing"
	_, body := a.get("/")
	if strings.Contains(body, "nav-dot") {
		t.Error("an alert dot shows with no failing channels")
	}
	if menu := accountMenuOf(t, body); !strings.Contains(menu, `href="/admin"`) || !strings.Contains(menu, `href="/admin/users"`) {
		t.Error("the admin's account menu misses Administration")
	}

	a.db.Exec(`UPDATE channels SET fail_count = 3`)
	_, body = a.get("/")
	for name, part := range map[string]string{"sidebar": sidebarOf(t, body), "account menu": accountMenuOf(t, body), "phone avatar": phoneBarOf(t, body)} {
		if !strings.Contains(part, "nav-dot") || !strings.Contains(part, text) {
			t.Errorf("%s does not show that a channel keeps failing", name)
		}
	}

	if _, err := auth.CreateUser(a.db, "user@example.com", "", "correct horse", false); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	user := &app{t: t, db: a.db, url: a.url, c: &http.Client{Jar: jar}}
	if code, _ := user.post("/login", url.Values{"email": {"user@example.com"}, "password": {"correct horse"}}); code != http.StatusOK {
		t.Fatalf("login: status %d", code)
	}
	_, body = user.get("/")
	if strings.Contains(body, "nav-dot") || strings.Contains(body, `href="/admin`) || strings.Contains(body, ">Administration<") {
		t.Error("someone who is not an admin sees the alert or Administration")
	}
}
