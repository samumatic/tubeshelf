// TubeShelf: a self-hosted YouTube subscription feed without a Google account.
package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/samumatic/tubeshelf/internal/auth"
	"github.com/samumatic/tubeshelf/internal/db"
	"github.com/samumatic/tubeshelf/internal/fetch"
	"github.com/samumatic/tubeshelf/internal/importv1"
	"github.com/samumatic/tubeshelf/internal/web"
	"github.com/samumatic/tubeshelf/internal/yt"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `tubeshelf [command]

  serve                     run the server (default)
  import-v1 [file]          import a TubeShelf v1 database (default: <data>/tubeshelf.db)
  reset-password <email>    set a new password for a user (read from stdin)
  make-admin <email>        give a user the admin role
  user-list                 list users, their role and how they sign in
  oidc-status               show whether only OIDC sign-in is allowed
  oidc-toggle [enable|disable]  allow only OIDC sign-in, or allow passwords again
  backup <file>             write a consistent copy of the database to <file>, safe while running
  health                    exit 0 if the local server answers (for container healthchecks)
  version, --version

Environment:
  TUBESHELF_DATA    data directory (default ./data)
  PORT              listen port (default 3000)
  TUBESHELF_URL     public URL (https://… also marks cookies Secure); needed for OIDC behind a proxy that rewrites Host
  TUBESHELF_HOST    listen address (default: all)
  TUBESHELF_SECRET  secret for encrypting OIDC client secrets (default: kept in <data>/.secret)
  TRUST_PROXY_HEADERS=1  use X-Forwarded-For for login rate limiting
  TUBESHELF_IMPORT_SKIP_OIDC=1  import v1 data even if an OIDC client secret cannot be decrypted
`

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	if err := run(cmd, os.Args[min(2, len(os.Args)):]); err != nil {
		fmt.Fprintln(os.Stderr, "tubeshelf:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	port := env("PORT", "3000")
	switch cmd {
	case "version", "--version", "-v":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "health":
		c := http.Client{Timeout: 3 * time.Second}
		host := env("TUBESHELF_HOST", "127.0.0.1")
		if host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		res, err := c.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return errors.New(res.Status)
		}
		return nil
	}

	dataDir := env("TUBESHELF_DATA", "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	d, err := db.Open(filepath.Join(dataDir, "shelf.db"))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer d.Close()
	secret, err := auth.LoadSecret(dataDir)
	if err != nil {
		return fmt.Errorf("load secret: %w", err)
	}
	v1Path := filepath.Join(dataDir, "tubeshelf.db")
	importV1 := func(path string) error {
		res, err := importv1.Run(d, path, secret, v1Secrets(dataDir), os.Getenv("TUBESHELF_IMPORT_SKIP_OIDC") == "1")
		if errors.Is(err, importv1.ErrProviderSecret) {
			return fmt.Errorf(`%w.
Nothing was imported. Start again with the secret your 1.x container used
(BETTER_AUTH_SECRET or OIDC_ENCRYPTION_KEY, same value as before).
To import anyway and re-enter the client secret under Settings > Sign-in later, set TUBESHELF_IMPORT_SKIP_OIDC=1`, err)
		}
		if err != nil {
			return err
		}
		slog.Info("imported v1 database", "file", path, "users", res.Users, "channels", res.Channels,
			"subscriptions", res.Subscriptions, "lists", res.Lists, "videos", res.Videos,
			"watch_states", res.WatchStates, "watch_later", res.WatchLater, "providers", res.Providers, "api_keys", res.APIKeys)
		return nil
	}

	switch cmd {
	case "import-v1":
		if len(args) > 0 {
			v1Path = args[0]
		}
		return importV1(v1Path)
	case "reset-password", "user-reset-password", "make-admin":
		if len(args) != 1 {
			return errors.New("usage: tubeshelf " + cmd + " <email>")
		}
		var id string
		if d.QueryRow(`SELECT id FROM users WHERE email = ?`, args[0]).Scan(&id) != nil {
			return fmt.Errorf("no user with email %s", args[0])
		}
		if cmd == "make-admin" {
			_, err := d.Exec(`UPDATE users SET is_admin = 1 WHERE id = ?`, id)
			return err
		}
		fmt.Fprint(os.Stderr, "New password: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		return auth.SetPassword(d, id, strings.TrimRight(line, "\r\n"))
	case "oidc-toggle", "toggle-oidc-only":
		return oidcToggle(d, args, os.Stdout)
	case "oidc-status", "get-oidc-only":
		return oidcStatus(d, os.Stdout)
	case "user-list", "list-local-users":
		return userList(d, os.Stdout)
	case "backup":
		if len(args) != 1 {
			return errors.New("usage: tubeshelf backup <file>")
		}
		// SQLite writes into an existing file only while it is empty.
		if err := db.CreatePrivate(args[0]); errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; choose a new file name", args[0])
		} else if err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		if _, err := d.Exec(`VACUUM INTO ?`, args[0]); err != nil {
			os.Remove(args[0])
			return fmt.Errorf("backup: %w", err)
		}
		fmt.Println("Backed up to", args[0]+". Keep it with", filepath.Join(dataDir, ".secret"), "(unless you set TUBESHELF_SECRET) and the branding folder; thumbnails and avatars are fetched again.")
		return nil
	case "serve":
	default:
		fmt.Print(usage)
		return fmt.Errorf("unknown command %q", cmd)
	}

	// Upgrading from v1: the old database sits next to the new one. Import it
	// once, on the first start; the v1 file is left untouched.
	if auth.UserCount(d) == 0 {
		if _, err := os.Stat(v1Path); err == nil {
			// Starting empty instead would let someone create a fresh admin
			// and make the import impossible, so a failed import stops here.
			if err := importV1(v1Path); err != nil {
				return fmt.Errorf("importing %s: %w", v1Path, err)
			}
		}
	}

	client := yt.New()
	fetcher := fetch.New(d, client)
	srv := &web.Server{DB: d, YT: client, Fetcher: fetcher, Secret: secret, DataDir: dataDir, Version: version}
	fetcher.OnPrune = srv.PruneMedia
	handler, err := srv.Handler()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fetched := make(chan struct{})
	go func() { fetcher.Run(ctx); close(fetched) }()

	httpSrv := &http.Server{
		Addr:              net.JoinHostPort(env("TUBESHELF_HOST", ""), port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	shutDown := make(chan struct{})
	go func() {
		defer close(shutDown)
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		httpSrv.Shutdown(shut)
	}()
	slog.Info("tubeshelf listening", "addr", httpSrv.Addr, "version", version, "data", dataDir)
	if auth.UserCount(d) == 0 {
		slog.Info("no accounts yet: open " + cmp.Or(strings.TrimRight(os.Getenv("TUBESHELF_URL"), "/"), "http://localhost:"+port) + "/setup to create the admin account")
	}
	if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// ListenAndServe returns as soon as Shutdown starts: let requests in flight and
	// the fetcher finish before the deferred Close takes the database away.
	<-shutDown
	<-fetched
	// Fold the write-ahead log into the database, so a copy of shelf.db alone is complete.
	d.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	slog.Info("tubeshelf stopped")
	return nil
}

// v1Secrets lists every place v1 could have taken its encryption secret from.
func v1Secrets(dataDir string) []string {
	var out []string
	for _, k := range []string{"OIDC_ENCRYPTION_KEY", "BETTER_AUTH_SECRET", "AUTH_SECRET", "SECRET_KEY"} {
		if v := os.Getenv(k); v != "" {
			out = append(out, v)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dataDir, ".better-auth-secret")); err == nil {
		out = append(out, strings.TrimSpace(string(b)))
	}
	return out
}
