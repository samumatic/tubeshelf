package web

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samumatic/tubeshelf/internal/auth"
)

// Guesses sent at the same moment count like guesses sent one after another.
func TestLoginLimitHoldsForParallelGuesses(t *testing.T) {
	a := newApp(t)
	a.signUp()
	// A hash at the real cost: only a slow check leaves guesses the time to overlap.
	hash, _ := auth.HashPassword("correct horse")
	a.db.Exec(`UPDATE users SET password_hash = ?`, hash)
	var mu sync.Mutex
	checked := 0
	var wg sync.WaitGroup
	for range 3 * limiterMax {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := (&http.Client{}).PostForm(a.url+"/login", url.Values{"email": {"admin@example.com"}, "password": {"wrong guess"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			if strings.Contains(string(body), "Wrong email or password") {
				mu.Lock()
				checked++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if checked > limiterMax {
		t.Errorf("%d parallel guesses were checked, the limit is %d", checked, limiterMax)
	}
}

func TestClientIP(t *testing.T) {
	ip := func(remote string, forwarded ...string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		r.Header["X-Forwarded-For"] = forwarded
		return clientIP(r)
	}
	// One IPv6 customer holds a whole /64 and could use a new address for every guess.
	if a, b := ip("[2001:db8:1:2::1]:1"), ip("[2001:db8:1:2:ffff::9]:2"); a != b {
		t.Errorf("two addresses of one /64 count apart: %s, %s", a, b)
	}
	if a, b := ip("[2001:db8:1:2::1]:1"), ip("[2001:db8:1:3::1]:1"); a == b {
		t.Error("two /64 networks count as one")
	}
	if got := ip("192.0.2.1:1", "198.51.100.9"); got != "192.0.2.1" {
		t.Errorf("untrusted X-Forwarded-For used: %s", got)
	}
	t.Setenv("TRUST_PROXY_HEADERS", "1")
	// A proxy may add its own header line below the client's instead of extending it.
	if got := ip("10.0.0.1:1", "203.0.113.7", "198.51.100.9"); got != "198.51.100.9" {
		t.Errorf("client's own X-Forwarded-For line used: %s", got)
	}
}

func TestCurrentPasswordGuessesAreLimited(t *testing.T) {
	a := newApp(t)
	a.signUp()
	for range limiterMax {
		a.post("/account/password", url.Values{"current": {"wrong guess"}, "new": {"another horse"}})
	}
	if _, body := a.post("/account/password", url.Values{"current": {"correct horse"}, "new": {"another horse"}}); !strings.Contains(body, "Too many attempts") {
		t.Error("the current password can be guessed without a limit")
	}
}

// An invite link is for choosing the first way in. It must not add a password
// to an account that has since been linked to a login provider or paused.
func TestInviteLinkEndsWithOtherSignIn(t *testing.T) {
	for name, change := range map[string]string{
		"linked": `UPDATE users SET oidc_issuer = 'https://idp', oidc_subject = 'kim' WHERE email = 'kim@example.com'`,
		"paused": `UPDATE users SET disabled = 1 WHERE email = 'kim@example.com'`,
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			a.signUp()
			a.post("/admin/users", url.Values{"email": {"kim@example.com"}})
			_, body := a.get("/admin/users/" + a.userID("kim@example.com"))
			_, rest, _ := strings.Cut(body, "/welcome?t=")
			tok, _, _ := strings.Cut(rest, `"`)
			if tok == "" {
				t.Fatal("no invite link")
			}
			a.db.Exec(change)
			a.post("/welcome", url.Values{"t": {tok}, "password": {"found the link"}})
			if a.count(`SELECT count(*) FROM users WHERE email = 'kim@example.com' AND password_hash IS NOT NULL`) != 0 {
				t.Error("an old invite link set a password")
			}
		})
	}
}

func TestSignedOutBodiesAreSmallAndQuick(t *testing.T) {
	a := newApp(t)
	a.signUp()
	// The right password behind more data than any sign-in form has: refused, not read into memory.
	c1 := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c1.PostForm(a.url+"/login", url.Values{"a": {strings.Repeat("x", 1<<20)}, "email": {"admin@example.com"}, "password": {"correct horse"}})
	if err == nil {
		res.Body.Close()
		if len(res.Cookies()) > 0 {
			t.Error("a 1 MB sign-in form was read")
		}
	}

	defer func(d time.Duration) { signedOutBodyTime = d }(signedOutBodyTime)
	signedOutBodyTime = 200 * time.Millisecond
	c, err := net.Dial("tcp", strings.TrimPrefix(a.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "POST /login HTTP/1.1\r\nHost: x\r\nAccept-Encoding: gzip\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\n\r\nemail=")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != nil {
		t.Errorf("a sign-in form that never arrives holds its connection: %v", err)
	}
}

func TestOIDCErrorTextIsNotShown(t *testing.T) {
	a := newApp(t)
	a.signUp()
	a.post("/logout", nil)
	u, _ := url.Parse(a.url + "/api/auth/oidc/")
	for query, want := range map[string]string{
		"access_denied":                "access_denied",
		"Call 555-0100 to get back in": "an unknown error",
	} {
		a.c.Jar.SetCookies(u, []*http.Cookie{{Name: flowCookie, Value: "x", Path: "/api/auth/oidc"}})
		_, body := a.get("/api/auth/oidc/callback?error=" + url.QueryEscape(query))
		if !strings.Contains(body, "Login provider refused: "+want) {
			t.Errorf("error %q: message lacks %q", query, want)
		}
	}
}
