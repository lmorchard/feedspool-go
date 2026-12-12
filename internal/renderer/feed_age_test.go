package renderer

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

func seedActiveAndDormantFeeds(t *testing.T, dbPath string) {
	t.Helper()
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	feeds := []struct {
		url, title string
		age        time.Duration
	}{
		{"https://active.example.com/feed.xml", "Active Channel", 10 * 24 * time.Hour},
		{"https://dormant.example.com/feed.xml", "Dormant Channel", 200 * 24 * time.Hour},
	}
	for i, f := range feeds {
		latest := now.Add(-f.age)
		if err := db.UpsertFeed(&database.Feed{
			URL:                 f.url,
			Title:               f.title,
			LastFetchTime:       now,
			LastSuccessfulFetch: now,
			LatestItemDate:      sql.NullTime{Time: latest, Valid: true},
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertItem(&database.Item{
			FeedURL:       f.url,
			GUID:          string(rune('x' + i)),
			Title:         f.title + " Episode",
			Link:          f.url + "#1",
			PublishedDate: latest,
		}); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
}

// TestMaxFeedAgeFiltersDormantFeedsEvenWithMinItems verifies that MaxFeedAge
// drops feeds whose newest item is older than the cutoff even when
// MinItemsPerFeed > 0 would otherwise keep them visible.
func TestMaxFeedAgeFiltersDormantFeedsEvenWithMinItems(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	seedActiveAndDormantFeeds(t, dbPath)

	out := filepath.Join(tmpDir, "build")
	res, err := ExecuteWorkflow(&WorkflowConfig{
		MaxAge:          testMaxAge24h,
		MaxFeedAge:      "180d",
		MinItemsPerFeed: 5,
		OutputDir:       out,
		Database:        dbPath,
	})
	if err != nil {
		t.Fatalf("ExecuteWorkflow() error = %v", err)
	}
	if res.FeedCount != 1 {
		t.Errorf("FeedCount = %d, want 1 (dormant feed should be excluded)", res.FeedCount)
	}

	idx, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(idx)
	if !strings.Contains(body, "Active Channel") {
		t.Errorf("index.html missing active feed")
	}
	if strings.Contains(body, "Dormant Channel") {
		t.Errorf("index.html still contains dormant feed older than MaxFeedAge")
	}
}

// TestMaxFeedAgeDisabledWhenZeroOrEmpty confirms "0" and "" leave dormant feeds
// visible when MinItemsPerFeed > 0.
func TestMaxFeedAgeDisabledWhenZeroOrEmpty(t *testing.T) {
	for _, val := range []string{"", "0"} {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")
		seedActiveAndDormantFeeds(t, dbPath)

		res, err := ExecuteWorkflow(&WorkflowConfig{
			MaxAge:          testMaxAge24h,
			MaxFeedAge:      val,
			MinItemsPerFeed: 5,
			OutputDir:       filepath.Join(tmpDir, "build"),
			Database:        dbPath,
		})
		if err != nil {
			t.Fatalf("MaxFeedAge=%q error = %v", val, err)
		}
		if res.FeedCount != 2 {
			t.Errorf("MaxFeedAge=%q FeedCount = %d, want 2", val, res.FeedCount)
		}
	}
}

// TestMaxFeedAgeRejectsInvalidDuration ensures bad duration strings fail cleanly.
func TestMaxFeedAgeRejectsInvalidDuration(t *testing.T) {
	cfg, _ := newTestWorkflow(t, true)
	cfg.MaxFeedAge = "not-a-duration"
	if _, err := ExecuteWorkflow(cfg); err == nil {
		t.Fatal("expected error for invalid MaxFeedAge, got nil")
	}
}

// TestSingleSiteOmitsAllSitesBackLink ensures single-site renders do not show
// the multi-site "All Sites" navigation link.
func TestSingleSiteOmitsAllSitesBackLink(t *testing.T) {
	cfg, _ := newTestWorkflow(t, true)
	if _, err := ExecuteWorkflow(cfg); err != nil {
		t.Fatalf("ExecuteWorkflow() error = %v", err)
	}
	idx, err := os.ReadFile(filepath.Join(cfg.OutputDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(idx), "All Sites") {
		t.Errorf("single-site index.html should not contain All Sites back-link")
	}
}
