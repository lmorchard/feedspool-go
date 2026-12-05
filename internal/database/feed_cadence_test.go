package database

import (
	"database/sql"
	"testing"
	"time"
)

// These tests cover the cadence estimate behind activity ordering (issue #86).

// seedCadenceFeed inserts a feed plus items at the given day offsets from a
// fixed reference date.
func seedCadenceFeed(t *testing.T, db *DB, url string, offsetsInDays ...int) {
	t.Helper()

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := db.UpsertFeed(&Feed{URL: url, Title: url}); err != nil {
		t.Fatalf("UpsertFeed %s: %v", url, err)
	}
	for i, offset := range offsetsInDays {
		date := base.AddDate(0, 0, offset)
		if err := db.UpsertItem(&Item{
			FeedURL:       url,
			GUID:          url + "-" + time.Duration(i).String(),
			PublishedDate: date,
			FirstSeen:     sql.NullTime{Time: date, Valid: true},
		}); err != nil {
			t.Fatalf("UpsertItem %s[%d]: %v", url, i, err)
		}
	}
}

func TestGetFeedCadencesMeasuresMedianGap(t *testing.T) {
	db := setupTestDB(t)

	// Gaps of 10, 10, 10 days: the median is 10.
	seedCadenceFeed(t, db, "https://example.com/ten", 0, 10, 20, 30)

	cadences, err := db.GetFeedCadences()
	if err != nil {
		t.Fatalf("GetFeedCadences: %v", err)
	}

	got := cadences["https://example.com/ten"]
	if got.SampleCount != 4 {
		t.Errorf("SampleCount = %d, want 4", got.SampleCount)
	}
	if got.MedianGapDays != 10 {
		t.Errorf("MedianGapDays = %v, want 10", got.MedianGapDays)
	}
}

// TestGetFeedCadencesIgnoresBursts pins the choice of median over mean: one
// burst of catch-up posts must not make a quiet feed look like a firehose.
func TestGetFeedCadencesIgnoresBursts(t *testing.T) {
	db := setupTestDB(t)

	// Mostly monthly, then four posts in one day at the end.
	seedCadenceFeed(t, db, "https://example.com/burst", 0, 30, 60, 90, 91, 91, 91)

	cadences, err := db.GetFeedCadences()
	if err != nil {
		t.Fatalf("GetFeedCadences: %v", err)
	}

	got := cadences["https://example.com/burst"]
	if got.MedianGapDays < 20 {
		t.Errorf("MedianGapDays = %v, want the monthly rhythm preserved (>= 20)", got.MedianGapDays)
	}
}

// TestGetFeedCadencesCollapsesDuplicateDates guards the 50 feeds in a
// representative database that carry repeated published_date values from bulk
// imports. A zero-length gap would drag the median toward zero.
func TestGetFeedCadencesCollapsesDuplicateDates(t *testing.T) {
	db := setupTestDB(t)

	// Same three dates repeated: without deduplication these produce zero gaps.
	seedCadenceFeed(t, db, "https://example.com/dupes", 0, 0, 20, 20, 40, 40)

	cadences, err := db.GetFeedCadences()
	if err != nil {
		t.Fatalf("GetFeedCadences: %v", err)
	}

	got := cadences["https://example.com/dupes"]
	if got.MedianGapDays != 20 {
		t.Errorf("MedianGapDays = %v, want 20 after collapsing duplicates", got.MedianGapDays)
	}
	if got.SampleCount != 3 {
		t.Errorf("SampleCount = %d, want 3 distinct dates", got.SampleCount)
	}
}

// TestGetFeedCadencesRequiresEnoughHistory pins the threshold: a feed with two
// dates yields one gap, which a single double-post would distort.
func TestGetFeedCadencesRequiresEnoughHistory(t *testing.T) {
	db := setupTestDB(t)

	seedCadenceFeed(t, db, "https://example.com/thin", 0, 7)

	cadences, err := db.GetFeedCadences()
	if err != nil {
		t.Fatalf("GetFeedCadences: %v", err)
	}

	got := cadences["https://example.com/thin"]
	if got.SampleCount != 2 {
		t.Errorf("SampleCount = %d, want 2", got.SampleCount)
	}
	if got.MedianGapDays != 0 {
		t.Errorf("MedianGapDays = %v, want 0 below the sample threshold", got.MedianGapDays)
	}
}

// TestGetFeedCadencesIgnoresArchivedItems keeps purged history out of the
// estimate.
func TestGetFeedCadencesIgnoresArchivedItems(t *testing.T) {
	db := setupTestDB(t)

	seedCadenceFeed(t, db, "https://example.com/archived", 0, 30, 60)

	// Archive the oldest item; two live dates remain, below the threshold.
	// UPDATE ... ORDER BY needs a build flag SQLite may not carry, so pick the
	// rowid to archive with a subquery instead.
	if _, err := db.conn.Exec(
		`UPDATE items SET archived = 1 WHERE id = (
			SELECT id FROM items WHERE feed_url = ? ORDER BY published_date ASC LIMIT 1
		)`,
		"https://example.com/archived",
	); err != nil {
		t.Fatalf("archive item: %v", err)
	}

	cadences, err := db.GetFeedCadences()
	if err != nil {
		t.Fatalf("GetFeedCadences: %v", err)
	}

	if got := cadences["https://example.com/archived"]; got.SampleCount != 2 {
		t.Errorf("SampleCount = %d, want 2 live dates", got.SampleCount)
	}
}

func TestMedianHelper(t *testing.T) {
	cases := []struct {
		name   string
		values []float64
		want   float64
	}{
		{"empty", nil, 0},
		{"single", []float64{5}, 5},
		{"odd", []float64{3, 1, 2}, 2},
		{"even", []float64{4, 1, 3, 2}, 2.5},
		{"unsorted", []float64{10, 1, 5}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := median(tc.values); got != tc.want {
				t.Errorf("median(%v) = %v, want %v", tc.values, got, tc.want)
			}
		})
	}
}
