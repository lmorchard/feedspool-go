package fetcher

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

const testFeedXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
    <channel>
        <title>Test Feed</title>
        <description>A test RSS feed</description>
        <link>https://example.com</link>
        <item>
            <title>Test Item 1</title>
            <link>https://example.com/item1</link>
            <description>First test item</description>
            <pubDate>Mon, 01 Jan 2024 12:00:00 GMT</pubDate>
            <guid>item-1</guid>
        </item>
        <item>
            <title>Test Item 2</title>
            <link>https://example.com/item2</link>
            <description>Second test item</description>
            <pubDate>Mon, 01 Jan 2024 13:00:00 GMT</pubDate>
            <guid>item-2</guid>
        </item>
    </channel>
</rss>`

const testScrapeHTML = `<html><body>
<article class="post"><a href="/one">First scraped item</a></article>
<article class="post"><a href="/two">Second scraped item</a></article>
</body></html>`

const testScrapeSelector = ".post"

func setupTestDatabase(t *testing.T) *database.DB {
	t.Helper()

	// Create temporary database file
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "fetcher_test.db")

	// Initialize database
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}

	// Cleanup function
	t.Cleanup(func() {
		db.Close()
		os.Remove(dbPath)
	})

	return db
}

func TestNewFetcher(t *testing.T) {
	db := setupTestDatabase(t)
	timeout := 30 * time.Second
	maxItems := 50
	force := true

	fetcher := NewFetcher(db, timeout, maxItems, force)

	if fetcher.timeout != timeout {
		t.Errorf("NewFetcher() timeout = %v, want %v", fetcher.timeout, timeout)
	}

	if fetcher.maxItems != maxItems {
		t.Errorf("NewFetcher() maxItems = %v, want %v", fetcher.maxItems, maxItems)
	}

	if fetcher.forceFlag != force {
		t.Errorf("NewFetcher() forceFlag = %v, want %v", fetcher.forceFlag, force)
	}

	// Note: The HTTP client timeout is now configured internally
	// and not directly exposed for testing. This is acceptable as the
	// timeout configuration is tested in the httpclient package.
}

func TestFetchFeedSuccess(t *testing.T) {
	const testETag = "test-etag"

	db := setupTestDatabase(t)

	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Header().Set("ETag", testETag)
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 12:00:00 GMT")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)

	if result.Error != nil {
		t.Errorf("FetchFeed() error = %v", result.Error)
	}

	if result.URL != server.URL {
		t.Errorf("FetchFeed() URL = %v, want %v", result.URL, server.URL)
	}

	if result.ItemCount != 2 {
		t.Errorf("FetchFeed() ItemCount = %v, want 2", result.ItemCount)
	}

	if result.Cached {
		t.Errorf("FetchFeed() should not be cached on first fetch")
	}

	if result.Feed == nil {
		t.Fatal("FetchFeed() Feed should not be nil")
	}

	if result.Feed.Title != "Test Feed" {
		t.Errorf("FetchFeed() Feed.Title = %v, want 'Test Feed'", result.Feed.Title)
	}

	if result.Feed.ETag != testETag {
		t.Errorf("FetchFeed() Feed.ETag = %v, want %q", result.Feed.ETag, testETag)
	}
}

func TestFetchFeedScrape(t *testing.T) {
	db := setupTestDatabase(t)
	const userAgent = "Scrape Reader/1.0"

	requests := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Clone(r.Context())
		w.Header().Set("ETag", "scrape-etag")
		_, _ = w.Write([]byte(testScrapeHTML))
	}))
	defer server.Close()

	if err := db.SetFeedConfig(server.URL, database.FeedTypeScrape, testScrapeSelector, userAgent); err != nil {
		t.Fatal(err)
	}
	fetcher := NewFetcher(db, 30*time.Second, 1, false)
	result := fetcher.FetchFeed(server.URL)
	if result.Error != nil {
		t.Fatalf("FetchFeed() error = %v", result.Error)
	}
	if result.ItemCount != 1 {
		t.Errorf("ItemCount = %d, want max-items-limited count 1", result.ItemCount)
	}
	if got := (<-requests).Header.Get("User-Agent"); got != userAgent {
		t.Errorf("User-Agent = %q, want %q", got, userAgent)
	}
	if result.Feed == nil || result.Feed.Type != database.FeedTypeScrape ||
		result.Feed.ScrapeSelector != testScrapeSelector {
		t.Fatalf("result.Feed = %#v, want preserved scrape config", result.Feed)
	}
	if result.Feed.ETag != "scrape-etag" {
		t.Errorf("ETag = %q, want scrape-etag", result.Feed.ETag)
	}

	items, err := db.GetItemsForFeed(server.URL, 0, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("len(GetItemsForFeed()) = %d, want 1", len(items))
	}
	if items[0].Link != server.URL+"/one" || items[0].Title != "First scraped item" {
		t.Errorf("scraped item = %#v", items[0])
	}
	if !items[0].PublishedDate.IsZero() {
		t.Errorf("PublishedDate = %v, want zero", items[0].PublishedDate)
	}
	var publishedDateIsNull bool
	if err := db.GetConnection().QueryRow(
		"SELECT published_date IS NULL FROM items WHERE feed_url = ?", server.URL,
	).Scan(&publishedDateIsNull); err != nil {
		t.Fatal(err)
	}
	if !publishedDateIsNull {
		t.Error("published_date is not SQL NULL")
	}
	if !items[0].FirstSeen.Valid {
		t.Error("FirstSeen is unset")
	}
	filteredItems, err := db.GetItemsForFeed(
		server.URL, 0, items[0].FirstSeen.Time.Add(-time.Minute), items[0].FirstSeen.Time.Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(filteredItems) != 1 {
		t.Errorf("time-filtered scraped items = %d, want 1 using first_seen fallback", len(filteredItems))
	}
}

func TestFetchFeedScrapeRequiresSelector(t *testing.T) {
	db := setupTestDatabase(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(testScrapeHTML))
	}))
	defer server.Close()

	if err := db.SetFeedConfig(server.URL, database.FeedTypeScrape, "", ""); err != nil {
		t.Fatal(err)
	}
	result := NewFetcher(db, 30*time.Second, 10, false).FetchFeed(server.URL)
	if result.Error == nil || !strings.Contains(result.Error.Error(), "selector") {
		t.Fatalf("FetchFeed() error = %v, want missing-selector error", result.Error)
	}
}

func TestFetchFeedScrapeUsesFinalRedirectURLAsBase(t *testing.T) {
	db := setupTestDatabase(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/archive" {
			http.Redirect(w, r, "/archive/", http.StatusMovedPermanently)
			return
		}
		_, _ = w.Write([]byte(`<article class="post"><a href="entry">Entry</a></article>`))
	}))
	defer server.Close()

	feedURL := server.URL + "/archive"
	if err := db.SetFeedConfig(feedURL, database.FeedTypeScrape, testScrapeSelector, ""); err != nil {
		t.Fatal(err)
	}
	result := NewFetcher(db, 30*time.Second, 10, false).FetchFeed(feedURL)
	if result.Error != nil {
		t.Fatalf("FetchFeed() error = %v", result.Error)
	}
	items, err := db.GetItemsForFeed(feedURL, 0, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Link != server.URL+"/archive/entry" {
		t.Errorf("items = %#v, want redirect-relative link", items)
	}
}

func TestFetchFeedParserChangeDoesNotUseStaleValidator(t *testing.T) {
	db := setupTestDatabase(t)
	const staleETag = "stale-parser-etag"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == staleETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(testScrapeHTML))
	}))
	defer server.Close()

	if err := db.UpsertFeed(&database.Feed{
		URL:            server.URL,
		Type:           database.FeedTypeScrape,
		ScrapeSelector: ".old",
		ETag:           staleETag,
		LastFetchTime:  time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetFeedConfig(server.URL, database.FeedTypeScrape, testScrapeSelector, ""); err != nil {
		t.Fatal(err)
	}
	result := NewFetcher(db, 30*time.Second, 10, false).FetchFeed(server.URL)
	if result.Error != nil || result.Cached || result.ItemCount != 2 {
		t.Errorf("FetchFeed() = %#v, want fresh scrape after parser change", result)
	}
}

func TestFetchFeedNotModified(t *testing.T) {
	const testETag = "test-etag"

	db := setupTestDatabase(t)

	// Create test server that returns 304 for conditional requests
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == testETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		w.Header().Set("Content-Type", "application/rss+xml")
		w.Header().Set("ETag", testETag)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	// First, insert a feed with ETag
	existingFeed := &database.Feed{
		URL:           server.URL,
		Title:         testExistingFeedTitle,
		ETag:          testETag,
		LastFetchTime: time.Now(),
		ErrorCount:    7,
		LastError:     "connection reset",
		FeedJSON:      database.JSON(`{"title": "Existing Feed"}`),
	}
	err := db.UpsertFeed(existingFeed)
	if err != nil {
		t.Fatal(err)
	}

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)

	if result.Error != nil {
		t.Errorf("FetchFeed() error = %v", result.Error)
	}

	if !result.Cached {
		t.Errorf("FetchFeed() should be cached when 304 returned")
	}

	if result.ItemCount != 0 {
		t.Errorf("FetchFeed() ItemCount = %v, want 0 for cached response", result.ItemCount)
	}

	stored, err := db.GetFeed(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ErrorCount != 0 {
		t.Errorf("ErrorCount = %d, want 0 after a 304", stored.ErrorCount)
	}
	if stored.LastError != "" {
		t.Errorf("LastError = %q, want empty after a 304", stored.LastError)
	}
}

func TestFetchFeedHTTPError(t *testing.T) {
	db := setupTestDatabase(t)

	// Create test server that returns 404
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)

	if result.Error == nil {
		t.Errorf("FetchFeed() should return error for 404 response")
	}

	if !strings.Contains(result.Error.Error(), "HTTP 404") {
		t.Errorf("FetchFeed() error should mention HTTP 404, got: %v", result.Error)
	}
}

func TestFetchFeedInvalidXML(t *testing.T) {
	db := setupTestDatabase(t)

	// Create test server that returns invalid XML
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("invalid xml content"))
	}))
	defer server.Close()

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)

	if result.Error == nil {
		t.Errorf("FetchFeed() should return error for invalid XML")
	}

	if !strings.Contains(result.Error.Error(), "failed to parse") {
		t.Errorf("FetchFeed() error should mention parsing failure, got: %v", result.Error)
	}
}

func TestFetchFeedMaxItems(t *testing.T) {
	db := setupTestDatabase(t)

	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	// Limit to 1 item
	fetcher := NewFetcher(db, 30*time.Second, 1, false)
	result := fetcher.FetchFeed(server.URL)

	if result.Error != nil {
		t.Errorf("FetchFeed() error = %v", result.Error)
	}

	if result.ItemCount != 1 {
		t.Errorf("FetchFeed() ItemCount = %v, want 1 (limited by maxItems)", result.ItemCount)
	}
}

func TestFetchFeedForce(t *testing.T) {
	db := setupTestDatabase(t)

	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++

		// Check that conditional headers are NOT sent when force=true
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
			t.Errorf("Conditional headers should not be sent when force=true")
		}

		w.Header().Set("Content-Type", "application/rss+xml")
		w.Header().Set("ETag", "test-etag")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	// Insert existing feed with ETag
	existingFeed := &database.Feed{
		URL:           server.URL,
		Title:         testExistingFeedTitle,
		ETag:          "test-etag",
		LastFetchTime: time.Now(),
		FeedJSON:      database.JSON(`{"title": "Existing Feed"}`),
	}
	err := db.UpsertFeed(existingFeed)
	if err != nil {
		t.Fatal(err)
	}

	// Fetch with force=true
	fetcher := NewFetcher(db, 30*time.Second, 100, true)
	result := fetcher.FetchFeed(server.URL)

	if result.Error != nil {
		t.Errorf("FetchFeed() error = %v", result.Error)
	}

	if result.Cached {
		t.Errorf("FetchFeed() should not be cached when force=true")
	}

	if requestCount != 1 {
		t.Errorf("Expected 1 request to server, got %d", requestCount)
	}
}

func TestFetchConcurrent(t *testing.T) {
	db := setupTestDatabase(t)

	// Create test servers
	server1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(strings.ReplaceAll(testFeedXML, "Test Feed", "Feed 1")))
	}))
	defer server1.Close()

	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(strings.ReplaceAll(testFeedXML, "Test Feed", "Feed 2")))
	}))
	defer server2.Close()

	urls := []string{server1.URL, server2.URL}
	results := FetchConcurrent(db, urls, 2, 30*time.Second, 100, 0, false)

	if len(results) != 2 {
		t.Errorf("FetchConcurrent() returned %d results, want 2", len(results))
	}

	successCount := 0
	for _, result := range results {
		if result.Error == nil {
			successCount++
		}
	}

	if successCount != 2 {
		t.Errorf("FetchConcurrent() had %d successes, want 2", successCount)
	}

	// Check that both feeds were processed
	foundFeed1 := false
	foundFeed2 := false

	for _, result := range results {
		if result.Error == nil && result.Feed != nil {
			if result.Feed.Title == "Feed 1" {
				foundFeed1 = true
			}
			if result.Feed.Title == "Feed 2" {
				foundFeed2 = true
			}
		}
	}

	if !foundFeed1 {
		t.Errorf("FetchConcurrent() did not process Feed 1")
	}

	if !foundFeed2 {
		t.Errorf("FetchConcurrent() did not process Feed 2")
	}
}

func TestFetchConcurrentWithMaxAge(t *testing.T) {
	db := setupTestDatabase(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	// Insert recently fetched feed
	recentFeed := &database.Feed{
		URL:           server.URL,
		Title:         "Recent Feed",
		LastFetchTime: time.Now(), // Just fetched
		FeedJSON:      database.JSON(`{"title": "Recent Feed"}`),
	}
	err := db.UpsertFeed(recentFeed)
	if err != nil {
		t.Fatal(err)
	}

	urls := []string{server.URL}
	maxAge := 1 * time.Hour // Skip feeds fetched within last hour

	results := FetchConcurrent(db, urls, 1, 30*time.Second, 100, maxAge, false)

	if len(results) != 1 {
		t.Errorf("FetchConcurrent() returned %d results, want 1", len(results))
	}

	result := results[0]
	if result.Error != nil {
		t.Errorf("FetchConcurrent() error = %v", result.Error)
	}

	if !result.Cached {
		t.Errorf("FetchConcurrent() should skip recently fetched feed (cached=true)")
	}
}

func TestFetchFeedUserAgentOverride(t *testing.T) {
	db := setupTestDatabase(t)
	const customUA = "MyCustomUserAgent/1.0"

	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != customUA {
			t.Errorf("Expected User-Agent %q, got %q", customUA, r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	// Pre-populate feed with custom User-Agent
	err := db.UpsertFeed(&database.Feed{
		URL:       server.URL,
		Title:     "Custom UA Feed",
		UserAgent: customUA,
	})
	if err != nil {
		t.Fatalf("Failed to pre-populate feed: %v", err)
	}

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)

	if result.Error != nil {
		t.Errorf("Expected no error, got %v", result.Error)
	}
}

// nonResponsiveTestError is the failure text the flag tests feed to
// updateFeedError, and nonResponsiveFeedTitle the title they seed; goconst
// requires one literal per repeated string.
const (
	nonResponsiveTestError = "context deadline exceeded"
	nonResponsiveFeedTitle = "Flagged Feed"
)

func TestUpdateFeedErrorFlagsNonResponsiveFeed(t *testing.T) {
	db := setupTestDatabase(t)
	fetcher := NewFetcher(db, 30*time.Second, 100, false)

	stale := &database.Feed{
		URL:                 "https://stale.example/feed",
		Title:               "Stale Feed",
		LastSuccessfulFetch: time.Now().UTC().Add(-60 * 24 * time.Hour),
	}
	if err := db.UpsertFeed(stale); err != nil {
		t.Fatal(err)
	}

	// Nine strikes behind a stale success are still inside the burst
	// tolerance; the verdict needs the tenth.
	for range nonResponsiveStrikeThreshold - 1 {
		fetcher.updateFeedError(stale, nonResponsiveTestError)
	}
	stored, err := db.GetFeed(stale.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ErrorCount != nonResponsiveStrikeThreshold-1 {
		t.Errorf("ErrorCount = %d, want %d", stored.ErrorCount, nonResponsiveStrikeThreshold-1)
	}
	if !stored.NonResponsiveAt.IsZero() {
		t.Errorf("NonResponsiveAt = %v, want zero below the strike threshold", stored.NonResponsiveAt)
	}

	fetcher.updateFeedError(stale, nonResponsiveTestError)
	stored, err = db.GetFeed(stale.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ErrorCount != nonResponsiveStrikeThreshold {
		t.Errorf("ErrorCount = %d, want %d", stored.ErrorCount, nonResponsiveStrikeThreshold)
	}
	if stored.NonResponsiveAt.IsZero() {
		t.Error("NonResponsiveAt is zero, want the feed flagged at the strike threshold")
	}
}

func TestUpdateFeedErrorLeavesFreshFeedUnflagged(t *testing.T) {
	db := setupTestDatabase(t)
	fetcher := NewFetcher(db, 30*time.Second, 100, false)

	fresh := &database.Feed{
		URL:                 "https://fresh.example/feed",
		Title:               "Fresh Feed",
		LastSuccessfulFetch: time.Now().UTC().Add(-24 * time.Hour),
	}
	if err := db.UpsertFeed(fresh); err != nil {
		t.Fatal(err)
	}

	for range nonResponsiveStrikeThreshold + 5 {
		fetcher.updateFeedError(fresh, "connection refused")
	}

	stored, err := db.GetFeed(fresh.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ErrorCount != nonResponsiveStrikeThreshold+5 {
		t.Errorf("ErrorCount = %d, want %d", stored.ErrorCount, nonResponsiveStrikeThreshold+5)
	}
	if !stored.NonResponsiveAt.IsZero() {
		t.Errorf("NonResponsiveAt = %v, want zero while the last success is recent", stored.NonResponsiveAt)
	}
}

func TestUpdateFeedErrorFlagsFeedThatNeverSucceeded(t *testing.T) {
	db := setupTestDatabase(t)
	fetcher := NewFetcher(db, 30*time.Second, 100, false)

	never := &database.Feed{
		URL:   "https://never.example/feed",
		Title: "Never Succeeded",
	}
	if err := db.UpsertFeed(never); err != nil {
		t.Fatal(err)
	}

	for range nonResponsiveStrikeThreshold {
		fetcher.updateFeedError(never, "no route to host")
	}

	stored, err := db.GetFeed(never.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NonResponsiveAt.IsZero() {
		t.Error("NonResponsiveAt is zero, want a feed with no recorded success flagged at the threshold")
	}
}

func TestFetchFeed304ClearsNonResponsiveFlag(t *testing.T) {
	db := setupTestDatabase(t)
	const etag = "flagged-etag"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	flagged := &database.Feed{
		URL:                 server.URL,
		Title:               nonResponsiveFeedTitle,
		ETag:                etag,
		ErrorCount:          nonResponsiveStrikeThreshold,
		LastError:           nonResponsiveTestError,
		NonResponsiveAt:     time.Now().UTC().Add(-2 * time.Hour),
		LastSuccessfulFetch: time.Now().UTC().Add(-60 * 24 * time.Hour),
	}
	if err := db.UpsertFeed(flagged); err != nil {
		t.Fatal(err)
	}

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)
	if result.Error != nil {
		t.Fatalf("FetchFeed() error = %v", result.Error)
	}
	if !result.Cached {
		t.Error("FetchFeed() should be cached when 304 returned")
	}

	stored, err := db.GetFeed(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ErrorCount != 0 {
		t.Errorf("ErrorCount = %d, want 0 after a 304", stored.ErrorCount)
	}
	if !stored.NonResponsiveAt.IsZero() {
		t.Errorf("NonResponsiveAt = %v, want cleared after a 304", stored.NonResponsiveAt)
	}
}

func TestFetchFeed200ClearsNonResponsiveFlag(t *testing.T) {
	db := setupTestDatabase(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(testFeedXML))
	}))
	defer server.Close()

	flagged := &database.Feed{
		URL:                 server.URL,
		Title:               nonResponsiveFeedTitle,
		ErrorCount:          nonResponsiveStrikeThreshold,
		LastError:           nonResponsiveTestError,
		NonResponsiveAt:     time.Now().UTC().Add(-2 * time.Hour),
		LastSuccessfulFetch: time.Now().UTC().Add(-60 * 24 * time.Hour),
	}
	if err := db.UpsertFeed(flagged); err != nil {
		t.Fatal(err)
	}

	fetcher := NewFetcher(db, 30*time.Second, 100, false)
	result := fetcher.FetchFeed(server.URL)
	if result.Error != nil {
		t.Fatalf("FetchFeed() error = %v", result.Error)
	}

	stored, err := db.GetFeed(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ErrorCount != 0 {
		t.Errorf("ErrorCount = %d, want 0 after a 200", stored.ErrorCount)
	}
	if !stored.NonResponsiveAt.IsZero() {
		t.Errorf("NonResponsiveAt = %v, want cleared after a 200", stored.NonResponsiveAt)
	}
}
