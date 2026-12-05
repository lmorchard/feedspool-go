package database

import (
	"database/sql"
	"testing"
	"time"
)

// These tests guard issue #85: every feed-level and link-metadata timestamp
// must be stored in a format SQLite can parse. Before the fix, those
// repositories bound raw time.Time values, so database/sql wrote them with
// time.String() and julianday() returned NULL for every one of them.

// Feed and link URLs reused across these tests.
const (
	exampleFeedURL     = "https://example.com/feed"
	exampleFeedTitle   = "Example"
	exampleLinkURL     = "https://example.com/a"
	exampleLaterURL    = "https://example.com/later"
	exampleEarlierURL  = "https://example.com/earlier"
	exampleBoundaryURL = "https://example.com/boundary"
)

// legacyTimeLayout is one stored timestamp shape plus a label for the subtest.
type legacyTimeLayout struct {
	name string
	raw  string
}

// legacyTimeLayouts are the stored shapes migration 15 has to cope with:
// Go's default time.String(), the same with a monotonic clock suffix, the
// layout a bare time.Now() produces, RFC3339Nano (already correct), and the
// zero time spelled out rather than stored as NULL.
func legacyTimeLayouts() []legacyTimeLayout {
	const monotonicRaw = "2026-08-25 18:30:28.683129625 +0000 UTC m=+11.418920879"
	return []legacyTimeLayout{
		{"go default", "2026-12-05 04:01:11.18223181 +0000 UTC"},
		{"go monotonic", monotonicRaw},
		{"offset form", "2025-09-04 23:57:39.08986674+00:00"},
		{"rfc3339nano", "2026-09-18T00:52:49.101904435Z"},
		{"date only", "2026-12-04"},
		{"zero time", "0001-01-01 00:00:00 +0000 UTC"},
	}
}

func TestMigration15IsRegistered(t *testing.T) {
	if maxMigrationVersion < migrationVersion15 {
		t.Errorf("maxMigrationVersion = %d, want at least %d", maxMigrationVersion, migrationVersion15)
	}
	if _, ok := migrationDescriptions()[migrationVersion15]; !ok {
		t.Error("migration 15 has no description")
	}
}

// TestMigration15NormalizesEveryKnownLayout seeds one feed row per legacy
// layout in each affected column, runs the migration, and asserts every value
// comes back parseable. This is the regression that would have caught #85.
func TestMigration15NormalizesEveryKnownLayout(t *testing.T) {
	for _, layout := range legacyTimeLayouts() {
		t.Run(layout.name, func(t *testing.T) {
			db := setupTestDB(t)
			seedFeedWithRawTimestamps(t, db, layout.raw)
			resetMigration15(t, db)

			if err := db.applyMigration15(); err != nil {
				t.Fatalf("applyMigration15: %v", err)
			}

			for _, column := range feedTimestampColumns() {
				assertColumnParses(t, db, "feeds", column, layout.name)
			}
		})
	}
}

// TestMigration15NormalizesURLLastFetchAt covers the second table the audit
// turned up, which stores a bare time.Now() including the monotonic suffix.
func TestMigration15NormalizesURLLastFetchAt(t *testing.T) {
	db := setupTestDB(t)

	raw := "2026-08-25 18:30:28.683129625 +0000 UTC m=+11.418920879"
	if _, err := db.conn.Exec(
		`INSERT INTO url_metadata (url, last_fetch_at) VALUES (?, ?)`,
		exampleLinkURL, raw,
	); err != nil {
		t.Fatalf("seed url_metadata: %v", err)
	}
	resetMigration15(t, db)

	if err := db.applyMigration15(); err != nil {
		t.Fatalf("applyMigration15: %v", err)
	}

	assertColumnParses(t, db, "url_metadata", "last_fetch_at", raw)
}

// TestMigration15TurnsZeroTimeIntoNull pins the second half of the fix: "never"
// is stored as NULL, not as year 1.
func TestMigration15TurnsZeroTimeIntoNull(t *testing.T) {
	db := setupTestDB(t)
	seedFeedWithRawTimestamps(t, db, "0001-01-01 00:00:00 +0000 UTC")
	resetMigration15(t, db)

	if err := db.applyMigration15(); err != nil {
		t.Fatalf("applyMigration15: %v", err)
	}

	for _, column := range feedTimestampColumns() {
		var value sql.NullString
		query := "SELECT " + column + " FROM feeds WHERE url = ?"
		if err := db.conn.QueryRow(query, exampleFeedURL).Scan(&value); err != nil {
			t.Fatalf("read %s: %v", column, err)
		}
		if value.Valid {
			t.Errorf("feeds.%s = %q, want NULL for a zero time", column, value.String)
		}
	}
}

// TestMigration15LeavesUnparseableValuesAlone follows migration 9's rule: a
// value this package cannot read is more likely an undocumented layout than
// something safe to discard.
func TestMigration15LeavesUnparseableValuesAlone(t *testing.T) {
	db := setupTestDB(t)

	const junk = "not a timestamp at all"
	if _, err := db.conn.Exec(
		`INSERT INTO feeds (url, last_updated) VALUES (?, ?)`,
		exampleFeedURL, junk,
	); err != nil {
		t.Fatalf("seed feed: %v", err)
	}
	resetMigration15(t, db)

	if err := db.applyMigration15(); err != nil {
		t.Fatalf("applyMigration15: %v", err)
	}

	var got sql.NullString
	if err := db.conn.QueryRow(
		`SELECT last_updated FROM feeds WHERE url = ?`, exampleFeedURL,
	).Scan(&got); err != nil {
		t.Fatalf("read last_updated: %v", err)
	}
	if !got.Valid || got.String != junk {
		t.Errorf("last_updated = %v, want the original %q preserved", got, junk)
	}
}

// TestUpsertFeedStoresParseableTimestamps is the forward-looking half: new
// writes must land in a parseable format without waiting for a migration.
func TestUpsertFeedStoresParseableTimestamps(t *testing.T) {
	db := setupTestDB(t)

	now := time.Now().UTC()
	feed := &Feed{
		URL:                 exampleFeedURL,
		Title:               exampleFeedTitle,
		LastUpdated:         now,
		LastFetchTime:       now,
		LastSuccessfulFetch: now,
		LatestItemDate:      sql.NullTime{Time: now, Valid: true},
	}
	if err := db.UpsertFeed(feed); err != nil {
		t.Fatalf("UpsertFeed: %v", err)
	}

	for _, column := range feedTimestampColumns() {
		assertColumnParses(t, db, "feeds", column, "UpsertFeed")
	}
}

// TestUpsertFeedStoresZeroTimeAsNull pins the zero-time binding on the write
// path, not just in the migration.
func TestUpsertFeedStoresZeroTimeAsNull(t *testing.T) {
	db := setupTestDB(t)

	feed := &Feed{URL: exampleFeedURL, Title: exampleFeedTitle}
	if err := db.UpsertFeed(feed); err != nil {
		t.Fatalf("UpsertFeed: %v", err)
	}

	var latest sql.NullString
	if err := db.conn.QueryRow(
		`SELECT latest_item_date FROM feeds WHERE url = ?`, feed.URL,
	).Scan(&latest); err != nil {
		t.Fatalf("read latest_item_date: %v", err)
	}
	if latest.Valid {
		t.Errorf("latest_item_date = %q, want NULL when LatestItemDate is unset", latest.String)
	}
}

// TestUpsertMetadataStoresParseableTimestamp covers the unfurl write path.
func TestUpsertMetadataStoresParseableTimestamp(t *testing.T) {
	db := setupTestDB(t)

	now := time.Now() // deliberately not .UTC(), as unfurl does
	metadata := &URLMetadata{
		URL:         exampleLinkURL,
		LastFetchAt: sql.NullTime{Time: now, Valid: true},
	}
	if err := db.UpsertMetadata(metadata); err != nil {
		t.Fatalf("UpsertMetadata: %v", err)
	}

	assertColumnParses(t, db, "url_metadata", "last_fetch_at", "UpsertMetadata")
}

// TestFeedOrderingIsChronologicalAcrossFractionalDigits guards the ORDER BY
// change: RFC3339Nano has variable-length fractional seconds, so a
// lexicographic sort puts "...:49.101904407Z" before "...:49Z". Ordering has
// to go through julianday() to be chronological.
func TestFeedOrderingIsChronologicalAcrossFractionalDigits(t *testing.T) {
	db := setupTestDB(t)

	// Same second, one value with more fractional digits. The one with extra
	// digits sorts *first* as text but is *later* in time.
	later := time.Date(2026, 12, 5, 4, 1, 49, 101904407, time.UTC)
	earlier := time.Date(2026, 12, 5, 4, 1, 49, 0, time.UTC)

	for name, stamp := range map[string]time.Time{
		exampleLaterURL:   later,
		exampleEarlierURL: earlier,
	} {
		feed := &Feed{
			URL:                 name,
			Title:               name,
			LastUpdated:         stamp,
			LastFetchTime:       stamp,
			LastSuccessfulFetch: stamp,
			LatestItemDate:      sql.NullTime{Time: stamp, Valid: true},
		}
		if err := db.UpsertFeed(feed); err != nil {
			t.Fatalf("UpsertFeed %s: %v", name, err)
		}
	}

	feeds, err := db.GetFeedsByURLs([]string{exampleLaterURL, exampleEarlierURL})
	if err != nil {
		t.Fatalf("GetFeedsByURLs: %v", err)
	}
	if len(feeds) != 2 {
		t.Fatalf("got %d feeds, want 2", len(feeds))
	}
	if feeds[0].URL != exampleLaterURL {
		t.Errorf("newest feed = %s, want %s", feeds[0].URL, exampleLaterURL)
	}
}

// TestTimeWindowIncludesBoundaryDateFeed guards the WHERE-clause fix. A feed
// whose latest item shares the window's start *date* but is later in the day
// must be included; comparing stored text against an RFC3339 bound dropped it,
// because ' ' sorts below 'T' at character 11.
func TestTimeWindowIncludesBoundaryDateFeed(t *testing.T) {
	db := setupTestDB(t)

	start := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

	// 22:52 on the window's start date: chronologically inside, but text
	// comparison against the bound used to exclude it.
	latest := time.Date(2026, 12, 4, 22, 52, 3, 0, time.UTC)
	feed := &Feed{
		URL:                 exampleBoundaryURL,
		Title:               "Boundary",
		LastUpdated:         latest,
		LastFetchTime:       latest,
		LastSuccessfulFetch: latest,
		LatestItemDate:      sql.NullTime{Time: latest, Valid: true},
	}
	if err := db.UpsertFeed(feed); err != nil {
		t.Fatalf("UpsertFeed: %v", err)
	}

	if err := db.UpsertItem(&Item{
		FeedURL:       feed.URL,
		GUID:          "boundary-item",
		Title:         "Boundary item",
		PublishedDate: latest,
		FirstSeen:     sql.NullTime{Time: latest, Valid: true},
	}); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}

	feeds, _, err := db.GetFeedsWithItemsByTimeRange(start, end, nil)
	if err != nil {
		t.Fatalf("GetFeedsWithItemsByTimeRange: %v", err)
	}

	for _, got := range feeds {
		if got.URL == feed.URL {
			return
		}
	}
	t.Errorf("feed with a latest item at %s was excluded from a window starting %s", latest, start)
}

// feedTimestampColumns are the feed columns migration 15 rewrites.
func feedTimestampColumns() []string {
	return []string{
		"last_updated",
		"last_fetch_time",
		"last_successful_fetch",
		"latest_item_date",
	}
}

// resetMigration15 un-records migration 15 so a test can run it against a
// database that setupTestDB has already fully migrated. The data rewrite is
// idempotent, but schema_migrations is not, so the row has to go first.
func resetMigration15(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.conn.Exec(
		`DELETE FROM schema_migrations WHERE version = ?`, migrationVersion15,
	); err != nil {
		t.Fatalf("reset migration 15: %v", err)
	}
}

// seedFeedWithRawTimestamps inserts a feed whose timestamp columns all hold the
// given raw string, bypassing UpsertFeed so the legacy format reaches the table.
func seedFeedWithRawTimestamps(t *testing.T, db *DB, raw string) {
	t.Helper()

	query := `
		INSERT INTO feeds (url, title, last_updated, last_fetch_time,
			last_successful_fetch, latest_item_date)
		VALUES (?, ?, ?, ?, ?, ?)
	`
	if _, err := db.conn.Exec(query,
		exampleFeedURL, exampleFeedTitle, raw, raw, raw, raw,
	); err != nil {
		t.Fatalf("seed feed with %q: %v", raw, err)
	}
}

// assertColumnParses fails when SQLite cannot parse the stored value.
func assertColumnParses(t *testing.T, db *DB, table, column, context string) {
	t.Helper()

	suffix := " WHERE " + column + " IS NOT NULL AND julianday(" + column + ") IS NULL"
	query := "SELECT COUNT(*) FROM " + table + suffix
	var unparseable int
	if err := db.conn.QueryRow(query).Scan(&unparseable); err != nil {
		t.Fatalf("check %s.%s: %v", table, column, err)
	}
	if unparseable > 0 {
		var sample sql.NullString
		sampleQuery := "SELECT " + column + " FROM " + table + suffix + " LIMIT 1"
		_ = db.conn.QueryRow(sampleQuery).Scan(&sample)
		t.Errorf("%s.%s has %d unparseable value(s) after %s, e.g. %q",
			table, column, unparseable, context, sample.String)
	}
}
