package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.4.0", "0.3.1", true},
		{"v0.10.0", "0.9.9", true},
		{"1.0.0", "0.99.99", true},
		{"0.3.1", "0.3.1", false},
		{"0.3.1", "0.4.0", false},
		{"", "0.3.1", false},
		{"0.4.0-rc.1", "0.3.1", false},
		{"0.4.0", "dev", false},
	}
	for _, tc := range cases {
		if got := Newer(tc.a, tc.b); got != tc.want {
			t.Errorf("Newer(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckRunsOncePerIntervalAndSurvivesFailures(t *testing.T) {
	var hits atomic.Int32
	var body atomic.Value
	body.Store("v0.4.0\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	c := &Checker{
		Current:   "0.3.1",
		URL:       srv.URL,
		StatePath: filepath.Join(t.TempDir(), "nested", "update-check.json"),
		Now:       func() time.Time { return now },
	}
	check := func(step string, want Result, wantHits int32) {
		t.Helper()
		if got := c.Check(context.Background()); got != want || hits.Load() != wantHits {
			t.Fatalf("%s: got %+v hits=%d, want %+v hits=%d", step, got, hits.Load(), want, wantHits)
		}
	}
	check("first run", Result{Latest: "0.4.0", Fresh: true}, 1)
	check("cached", Result{Latest: "0.4.0"}, 1)

	now = now.Add(checkInterval)
	body.Store("<html>captive portal</html>")
	check("bad response keeps last known release", Result{Latest: "0.4.0", Fresh: true}, 2)

	c.Current = "0.4.0"
	check("after upgrade", Result{}, 2)

	c.Current = "dev"
	now = now.Add(checkInterval)
	check("development build", Result{}, 2)

	// The parent of the state file is a regular file, so the state cannot be saved.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.Current, c.StatePath = "0.3.1", filepath.Join(blocker, "update-check.json")
	check("unwritable state", Result{}, 2)
}

func TestCheckerCheckReleasesLockDuringHTTPFetch(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = w.Write([]byte("v0.4.0\n"))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	c := &Checker{
		Current:   "0.3.1",
		URL:       srv.URL,
		StatePath: filepath.Join(t.TempDir(), "update-check.json"),
		Now:       func() time.Time { return now },
	}

	resCh := make(chan Result, 1)
	go func() {
		resCh <- c.Check(context.Background())
	}()

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for HTTP fetch to start")
	}

	// While Check is blocked in network I/O, concurrent lock callers must not block.
	done := make(chan string, 1)
	go func() {
		c.ObserveLatest("0.5.0")
		done <- c.ObservedNewer()
	}()

	select {
	case got := <-done:
		if got != "0.5.0" {
			t.Fatalf("ObservedNewer = %q, want 0.5.0", got)
		}
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("ObserveLatest/ObservedNewer blocked while Check was doing HTTP I/O")
	}

	close(release)
	select {
	case res := <-resCh:
		if res != (Result{Latest: "0.5.0", Fresh: true}) {
			t.Fatalf("Check result = %+v, want {Latest:0.5.0 Fresh:true}", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Check to finish")
	}
}

func TestCheckerCheckAllowsRollbackWhenRemoteLatestDrops(t *testing.T) {
	var body atomic.Value
	body.Store("v0.5.0\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "update-check.json")
	c := &Checker{
		Current:   "0.3.1",
		URL:       srv.URL,
		StatePath: statePath,
		Now:       func() time.Time { return now },
	}

	if got := c.Check(context.Background()); got != (Result{Latest: "0.5.0", Fresh: true}) {
		t.Fatalf("initial Check = %+v, want {Latest:0.5.0 Fresh:true}", got)
	}

	// Remote latest.txt rolls back from v0.5.0 to v0.4.0 on the next refresh window.
	now = now.Add(checkInterval)
	body.Store("v0.4.0\n")
	if got := c.Check(context.Background()); got != (Result{Latest: "0.4.0", Fresh: true}) {
		t.Fatalf("post-rollback Check = %+v, want {Latest:0.4.0 Fresh:true}", got)
	}
	if got := c.Check(context.Background()); got != (Result{Latest: "0.4.0", Fresh: false}) {
		t.Fatalf("cached Check after rollback = %+v, want {Latest:0.4.0 Fresh:false}", got)
	}
	if got := c.CachedNewer(); got != "0.4.0" {
		t.Fatalf("CachedNewer after rollback = %q, want 0.4.0", got)
	}
}
