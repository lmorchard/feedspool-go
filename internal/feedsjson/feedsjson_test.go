package feedsjson

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

// Shared test fixtures, hoisted so goconst stays quiet, matching the other
// packages in this repo.
const (
	feedAURL   = "https://a.example/feed"
	feedBURL   = "https://b.example/feed"
	feedATitle = "A Feed"
)

func nullable(t time.Time) sql.NullTime {
	return sql.NullTime{Time: t, Valid: !t.IsZero()}
}

func TestBuildCapsFutureDatedItems(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	future := now.AddDate(19, 9, 0) // ~19 years ahead, as real feeds do

	doc := Build([]*database.Feed{{
		URL:            "https://future.example/feed",
		LatestItemDate: nullable(future),
	}}, now)

	got := doc.Feeds["https://future.example/feed"].LastPost
	want := now.Format(time.RFC3339)
	if got != want {
		t.Errorf("LastPost = %q, want the capped %q", got, want)
	}
	// The whole point of the cap: an uncapped value would sort this feed above
	// every genuinely recent one, forever.
	if got > want {
		t.Errorf("LastPost %q sorts ahead of now %q", got, want)
	}
}

func TestBuildFallsBackToLastUpdated(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	updated := now.Add(-48 * time.Hour)

	doc := Build([]*database.Feed{{
		URL:         "https://nulldate.example/feed",
		LastUpdated: updated,
		// LatestItemDate unset, as it is for feeds whose items carry no date.
	}}, now)

	if got, want := doc.Feeds["https://nulldate.example/feed"].LastPost, updated.Format(time.RFC3339); got != want {
		t.Errorf("LastPost = %q, want the LastUpdated fallback %q", got, want)
	}
}

func TestBuildOmitsUnknownTimestamps(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)

	doc := Build([]*database.Feed{{URL: "https://brand-new.example/feed"}}, now)
	entry := doc.Feeds["https://brand-new.example/feed"]

	if entry.LastPost != "" {
		t.Errorf("LastPost = %q, want empty for an unknown date", entry.LastPost)
	}
	if entry.LastFetch != "" {
		t.Errorf("LastFetch = %q, want empty for an unknown date", entry.LastFetch)
	}
}

func TestBuildCountsOnlyRealFeeds(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)

	doc := Build([]*database.Feed{
		{URL: feedAURL},
		{URL: feedBURL, ErrorCount: 3},
		{URL: ""}, // skipped
		nil,       // skipped
	}, now)

	if doc.FeedCount != 2 || len(doc.Feeds) != 2 {
		t.Errorf("FeedCount = %d, feeds = %d, want 2 and 2", doc.FeedCount, len(doc.Feeds))
	}
	if got := doc.Feeds[feedBURL].ErrorCount; got != 3 {
		t.Errorf("ErrorCount = %d, want 3", got)
	}
}

// A consumer in another container has to be able to read this. os.CreateTemp
// makes its file 0600 regardless of umask, so a write that forgets to widen the
// mode leaves an unreadable sidecar -- and the reader sees an empty file, not a
// permission error.
func TestWriteMakesDestinationWorldReadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), DefaultFilename)
	doc := Build([]*database.Feed{{URL: feedAURL}}, time.Now())

	if err := Write(path, doc); err != nil {
		t.Fatalf("Write: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got, want := info.Mode().Perm(), os.FileMode(0o644); got != want {
		t.Errorf("mode = %04o, want %04o", got, want)
	}
}

func TestWriteIsAtomicAndLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DefaultFilename)
	doc := Build([]*database.Feed{{URL: feedAURL}}, time.Now())

	if err := Write(path, doc); err != nil {
		t.Fatalf("Write: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != DefaultFilename {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("directory holds %v, want only %s", names, DefaultFilename)
	}
}

func TestWriteReplacesExistingFileWholesale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DefaultFilename)

	first := Build([]*database.Feed{
		{URL: feedAURL},
		{URL: feedBURL},
	}, time.Now())
	if err := Write(path, first); err != nil {
		t.Fatalf("first Write: %v", err)
	}

	second := Build([]*database.Feed{{URL: feedAURL}}, time.Now())
	if err := Write(path, second); err != nil {
		t.Fatalf("second Write: %v", err)
	}

	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var got Document
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Feeds) != 1 {
		t.Errorf("feeds after rewrite = %d, want 1 (a stale entry was not dropped)", len(got.Feeds))
	}
}

func TestDocumentRoundTrips(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	doc := Build([]*database.Feed{{
		URL:            feedAURL,
		Title:          feedATitle,
		LatestItemDate: nullable(now.Add(-time.Hour)),
		ErrorCount:     2,
	}}, now)

	payload, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Document
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if got.FormatVersion != FormatVersion {
		t.Errorf("FormatVersion = %d, want %d", got.FormatVersion, FormatVersion)
	}
	if got.GeneratedAt != now.Format(time.RFC3339) {
		t.Errorf("GeneratedAt = %q, want %q", got.GeneratedAt, now.Format(time.RFC3339))
	}
	entry := got.Feeds[feedAURL]
	if entry.Title != feedATitle || entry.ErrorCount != 2 {
		t.Errorf("entry = %+v, want title A Feed and 2 errors", entry)
	}
	if entry.LastPost != now.Add(-time.Hour).Format(time.RFC3339) {
		t.Errorf("LastPost = %q, want %q", entry.LastPost, now.Add(-time.Hour).Format(time.RFC3339))
	}
}
