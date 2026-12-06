package fetch

import (
	"context"
	"testing"
	"time"

	"github.com/samumatic/tubeshelf/internal/yt"
)

// RefreshAll and Retry make channels due now and wake the loop; Retry also
// forgets the failure count, so the next failure starts the backoff afresh.
func TestRefreshAllAndRetry(t *testing.T) {
	d, _, f, _ := setup(t)
	d.Exec(`UPDATE channels SET next_fetch_at = 9999999999, fail_count = 4`)
	f.RefreshAll()
	var next, fails int64
	d.QueryRow(`SELECT next_fetch_at, fail_count FROM channels`).Scan(&next, &fails)
	if next != 0 || fails != 4 {
		t.Errorf("after RefreshAll: next %d, fails %d; want 0 and the count kept", next, fails)
	}
	select {
	case <-f.wake:
	default:
		t.Error("RefreshAll did not wake the loop")
	}
	d.Exec(`UPDATE channels SET next_fetch_at = 9999999999`)
	f.Retry(chanID)
	d.QueryRow(`SELECT next_fetch_at, fail_count FROM channels`).Scan(&next, &fails)
	if next != 0 || fails != 0 {
		t.Errorf("after Retry: next %d, fails %d; want both 0", next, fails)
	}
	// Wake never blocks, however often it is called.
	f.Wake()
	f.Wake()
}

// A hand refresh reads the Videos tab once more, on the next fetch only.
func TestRescrapeReadsUploadsOnce(t *testing.T) {
	_, src, f, _ := setup(t)
	src.feed = &yt.Feed{Title: "T"}
	f.Pass(context.Background())
	first := src.uploadCalls
	f.Rescrape(chanID)
	f.Pass(context.Background())
	if src.uploadCalls != first+1 {
		t.Fatalf("Rescrape: %d upload reads, want %d", src.uploadCalls, first+1)
	}
	f.Retry(chanID)
	f.Pass(context.Background())
	if src.uploadCalls != first+1 {
		t.Errorf("a later fetch read the Videos tab again (%d reads)", src.uploadCalls)
	}
}

// Run passes at once, and returns when its context ends.
func TestRunStopsWithContext(t *testing.T) {
	_, src, f, _ := setup(t)
	src.feed = &yt.Feed{Title: "T"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop after its context was cancelled")
	}
}
