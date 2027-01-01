package database

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

func normalizeFeedParserConfig(feedType, scrapeSelector string) (normalizedType, normalizedSelector string) {
	if strings.EqualFold(strings.TrimSpace(feedType), FeedTypeScrape) {
		return FeedTypeScrape, strings.TrimSpace(scrapeSelector)
	}
	return FeedTypeRSS, ""
}

// UpsertFeed inserts or updates a feed record in the database.
func (db *DB) UpsertFeed(feed *Feed) error {
	feedType, scrapeSelector := normalizeFeedParserConfig(feed.Type, feed.ScrapeSelector)
	query := `
		INSERT INTO feeds (url, title, description, last_updated, etag, last_modified,
			last_fetch_time, last_successful_fetch, error_count, user_agent, type, scrape_selector,
			last_error, latest_item_date, feed_json, non_responsive_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(url) DO UPDATE SET
			title = excluded.title,
			description = excluded.description,
			last_updated = excluded.last_updated,
			etag = excluded.etag,
			last_modified = excluded.last_modified,
			last_fetch_time = excluded.last_fetch_time,
			last_successful_fetch = excluded.last_successful_fetch,
			error_count = excluded.error_count,
			user_agent = COALESCE(NULLIF(excluded.user_agent, ''), feeds.user_agent),
			type = excluded.type,
			scrape_selector = excluded.scrape_selector,
			last_error = excluded.last_error,
			latest_item_date = COALESCE(excluded.latest_item_date, feeds.latest_item_date),
			feed_json = excluded.feed_json,
			non_responsive_at = excluded.non_responsive_at
	`

	_, err := db.conn.Exec(query,
		feed.URL, feed.Title, feed.Description, databaseTime(feed.LastUpdated), feed.ETag,
		feed.LastModified, databaseTime(feed.LastFetchTime), databaseTime(feed.LastSuccessfulFetch),
		feed.ErrorCount, feed.UserAgent, feedType, scrapeSelector,
		feed.LastError, databaseNullTime(feed.LatestItemDate), feed.FeedJSON,
		databaseTime(feed.NonResponsiveAt))
	if err != nil {
		return fmt.Errorf("failed to upsert feed: %w", err)
	}

	logrus.Debugf("Upserted feed: %s", feed.URL)
	return nil
}

// SetFeedConfig inserts or exactly updates authoritative list-backed configuration.
func (db *DB) SetFeedConfig(url, feedType, scrapeSelector, userAgent string) error {
	feedType, scrapeSelector = normalizeFeedParserConfig(feedType, scrapeSelector)
	_, err := db.conn.Exec(`
		INSERT INTO feeds (
			url, user_agent, type, scrape_selector, last_updated, last_fetch_time, last_successful_fetch
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(url) DO UPDATE SET
			user_agent = excluded.user_agent,
			type = excluded.type,
			scrape_selector = excluded.scrape_selector,
			etag = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN '' ELSE feeds.etag END,
			last_modified = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN '' ELSE feeds.last_modified END,
			last_fetch_time = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN excluded.last_fetch_time ELSE feeds.last_fetch_time END,
			last_successful_fetch = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN excluded.last_successful_fetch ELSE feeds.last_successful_fetch END
	`, url, userAgent, feedType, scrapeSelector, nil, nil, nil) // nil: no fetch history yet
	if err != nil {
		return fmt.Errorf("failed to set configuration for feed %s: %w", url, err)
	}
	return nil
}

// SetFeedParserConfig updates parser configuration while preserving User-Agent.
// Changing parser semantics invalidates validators and freshness timestamps so
// the next fetch must parse a complete response with the new configuration.
func (db *DB) SetFeedParserConfig(url, feedType, scrapeSelector string) error {
	feedType, scrapeSelector = normalizeFeedParserConfig(feedType, scrapeSelector)
	_, err := db.conn.Exec(`
		INSERT INTO feeds (
			url, type, scrape_selector, last_updated, last_fetch_time, last_successful_fetch
		) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(url) DO UPDATE SET
			type = excluded.type,
			scrape_selector = excluded.scrape_selector,
			etag = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN '' ELSE feeds.etag END,
			last_modified = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN '' ELSE feeds.last_modified END,
			last_fetch_time = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN excluded.last_fetch_time ELSE feeds.last_fetch_time END,
			last_successful_fetch = CASE WHEN feeds.type != excluded.type OR feeds.scrape_selector != excluded.scrape_selector
				THEN excluded.last_successful_fetch ELSE feeds.last_successful_fetch END
	`, url, feedType, scrapeSelector, nil, nil, nil) // nil: no fetch history yet
	if err != nil {
		return fmt.Errorf("failed to set parser configuration for feed %s: %w", url, err)
	}
	return nil
}

// SetFeedUserAgent inserts or updates only a feed's User-Agent override.
func (db *DB) SetFeedUserAgent(url, userAgent string) error {
	_, err := db.conn.Exec(`
		INSERT INTO feeds (
			url, user_agent, last_updated, last_fetch_time, last_successful_fetch
		) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(url) DO UPDATE SET user_agent = excluded.user_agent
	`, url, userAgent, nil, nil, nil) // nil: no fetch history yet
	if err != nil {
		return fmt.Errorf("failed to set User-Agent for feed %s: %w", url, err)
	}
	return nil
}

// GetFeed retrieves a feed by URL from the database.
func (db *DB) GetFeed(url string) (*Feed, error) {
	query := `
		SELECT url, title, description, last_updated, etag, last_modified,
			last_fetch_time, last_successful_fetch, error_count, user_agent, type, scrape_selector,
			last_error, latest_item_date, feed_json, non_responsive_at
		FROM feeds WHERE url = ?
	`

	feed := &Feed{}
	err := db.conn.QueryRow(query, url).Scan(
		&feed.URL, &feed.Title, &feed.Description, scanNullableTime(&feed.LastUpdated), &feed.ETag,
		&feed.LastModified, scanNullableTime(&feed.LastFetchTime), scanNullableTime(&feed.LastSuccessfulFetch),
		&feed.ErrorCount, &feed.UserAgent, &feed.Type, &feed.ScrapeSelector,
		&feed.LastError, &feed.LatestItemDate, &feed.FeedJSON,
		scanNullableTime(&feed.NonResponsiveAt),
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get feed: %w", err)
	}

	return feed, nil
}

// GetAllFeeds retrieves all feeds from the database, ordered by URL.
func (db *DB) GetAllFeeds() ([]*Feed, error) {
	query := `
		SELECT url, title, description, last_updated, etag, last_modified,
			last_fetch_time, last_successful_fetch, error_count, user_agent, type, scrape_selector,
			last_error, latest_item_date, feed_json, non_responsive_at
		FROM feeds ORDER BY url
	`

	rows, err := db.conn.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to get feeds: %w", err)
	}
	defer rows.Close()

	feeds := []*Feed{}
	for rows.Next() {
		feed := &Feed{}
		err := rows.Scan(
			&feed.URL, &feed.Title, &feed.Description, scanNullableTime(&feed.LastUpdated), &feed.ETag,
			&feed.LastModified, scanNullableTime(&feed.LastFetchTime), scanNullableTime(&feed.LastSuccessfulFetch),
			&feed.ErrorCount, &feed.UserAgent, &feed.Type, &feed.ScrapeSelector,
			&feed.LastError, &feed.LatestItemDate, &feed.FeedJSON,
			scanNullableTime(&feed.NonResponsiveAt),
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan feed: %w", err)
		}
		feeds = append(feeds, feed)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over feeds: %w", err)
	}

	return feeds, nil
}

// GetFeedSummaries retrieves tracked feeds with item and fetch statistics.
func (db *DB) GetFeedSummaries() ([]FeedSummary, error) {
	query := `
		SELECT f.url, f.title, f.last_fetch_time, COUNT(i.id), f.error_count,
			f.non_responsive_at
		FROM feeds f
		LEFT JOIN items i ON i.feed_url = f.url
		GROUP BY f.url
		ORDER BY f.url
	`
	rows, err := db.conn.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to get feed summaries: %w", err)
	}
	defer rows.Close()

	summaries := []FeedSummary{}
	for rows.Next() {
		var summary FeedSummary
		if err := rows.Scan(
			&summary.URL,
			&summary.Title,
			&summary.LastFetchTime,
			&summary.ItemCount,
			&summary.ErrorCount,
			&summary.NonResponsiveAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan feed summary: %w", err)
		}
		if summary.LastFetchTime.Valid && summary.LastFetchTime.Time.IsZero() {
			summary.LastFetchTime = sql.NullTime{}
		}
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating feed summaries: %w", err)
	}
	return summaries, nil
}

// GetSpoolStatus retrieves aggregate feed, item, and fetch health counts.
func (db *DB) GetSpoolStatus() (*SpoolStatus, error) {
	query := `
		SELECT
			(SELECT COUNT(*) FROM feeds),
			(SELECT COUNT(*) FROM items),
			(SELECT COUNT(*) FROM feeds WHERE error_count > 0),
			(SELECT COALESCE(SUM(error_count), 0) FROM feeds)
	`
	var status SpoolStatus
	if err := db.conn.QueryRow(query).Scan(
		&status.FeedCount,
		&status.ItemCount,
		&status.FailingFeedCount,
		&status.ConsecutiveErrorCount,
	); err != nil {
		return nil, fmt.Errorf("failed to get spool status: %w", err)
	}
	rows, err := db.conn.Query("SELECT last_fetch_time FROM feeds WHERE last_fetch_time IS NOT NULL")
	if err != nil {
		return nil, fmt.Errorf("failed to get fetch times: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var candidate sql.NullTime
		if err := rows.Scan(&candidate); err != nil {
			return nil, fmt.Errorf("failed to scan fetch time: %w", err)
		}
		if candidate.Valid && !candidate.Time.IsZero() &&
			(!status.LastFetchTime.Valid || candidate.Time.After(status.LastFetchTime.Time)) {
			status.LastFetchTime = candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate fetch times: %w", err)
	}
	return &status, nil
}

// FindFeedsByURLSubstring retrieves feeds whose URLs contain query.
func (db *DB) FindFeedsByURLSubstring(query string) ([]*Feed, error) {
	statement := `
		SELECT url, title, description, last_updated, etag, last_modified,
			last_fetch_time, last_successful_fetch, error_count, user_agent,
			last_error, latest_item_date, feed_json, non_responsive_at
		FROM feeds
		WHERE instr(lower(url), lower(?)) > 0
		ORDER BY url
	`
	rows, err := db.conn.Query(statement, query)
	if err != nil {
		return nil, fmt.Errorf("failed to find feeds: %w", err)
	}
	defer rows.Close()

	feeds := []*Feed{}
	for rows.Next() {
		feed := &Feed{}
		if err := rows.Scan(
			&feed.URL,
			&feed.Title,
			&feed.Description,
			scanNullableTime(&feed.LastUpdated),
			&feed.ETag,
			&feed.LastModified,
			scanNullableTime(&feed.LastFetchTime),
			scanNullableTime(&feed.LastSuccessfulFetch),
			&feed.ErrorCount,
			&feed.UserAgent,
			&feed.LastError,
			&feed.LatestItemDate,
			&feed.FeedJSON,
			scanNullableTime(&feed.NonResponsiveAt),
		); err != nil {
			return nil, fmt.Errorf("failed to scan matching feed: %w", err)
		}
		feeds = append(feeds, feed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating matching feeds: %w", err)
	}
	return feeds, nil
}

// DeleteFeed deletes a feed and all its associated items from the database.
func (db *DB) DeleteFeed(url string) error {
	_, err := db.conn.Exec("DELETE FROM feeds WHERE url = ?", url)
	if err != nil {
		return fmt.Errorf("failed to delete feed: %w", err)
	}

	logrus.Debugf("Deleted feed: %s", url)
	return nil
}

// GetFeedURLs retrieves all feed URLs from the database, ordered by URL.
func (db *DB) GetFeedURLs() ([]string, error) {
	rows, err := db.conn.Query("SELECT url FROM feeds ORDER BY url")
	if err != nil {
		return nil, fmt.Errorf("failed to get feed URLs: %w", err)
	}
	defer rows.Close()

	urls := []string{}
	for rows.Next() {
		var url string
		if err := rows.Scan(&url); err != nil {
			return nil, fmt.Errorf("failed to scan URL: %w", err)
		}
		urls = append(urls, url)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over URLs: %w", err)
	}

	return urls, nil
}

// GetFeedsWithItemsByTimeRange gets feeds and their items within a specific time range.
func (db *DB) GetFeedsWithItemsByTimeRange(start, end time.Time, feedURLs []string) ([]Feed, map[string][]Item, error) {
	start = start.UTC()
	end = end.UTC()

	// Build feeds query
	// Use latest_item_date to determine if feed has recent items, falling back to last_updated.
	// Bound arguments go through julianday() as well: comparing parsed instants is
	// the only comparison that holds, since these columns hold text.
	feedsQuery := `
		SELECT f.url, f.title, f.description, f.last_updated, f.etag, f.last_modified,
			f.last_fetch_time, f.last_successful_fetch, f.error_count, f.user_agent,
			f.type, f.scrape_selector, f.last_error, f.latest_item_date, f.feed_json,
			f.non_responsive_at
		FROM feeds f
		WHERE julianday(COALESCE(f.latest_item_date, f.last_updated)) >= julianday(?)
			AND julianday(COALESCE(f.latest_item_date, f.last_updated)) <= julianday(?)
	`
	feedsArgs := []interface{}{formatDatabaseTime(start), formatDatabaseTime(end)}

	// Add feed URL filtering if specified
	if len(feedURLs) > 0 {
		placeholders := make([]string, len(feedURLs))
		for i, url := range feedURLs {
			placeholders[i] = "?"
			feedsArgs = append(feedsArgs, url)
		}
		// #nosec G202 - Only generated "?" placeholders are concatenated; every
		// URL is bound as a query argument. SQL has no way to parameterize a
		// variable-length IN list as a single value.
		feedsQuery += " AND f.url IN (" + strings.Join(placeholders, ",") + ")"
	}

	// Order by latest item date (newest first), falling back to last_updated if null.
	// julianday() rather than raw text: the stored values are RFC3339Nano, whose
	// fractional digits vary in length, so a lexicographic sort puts
	// "...:49.101904407Z" before "...:49Z". Sorting the parsed instant is the
	// only ordering that is actually chronological.
	feedsQuery += " ORDER BY COALESCE(" +
		"CASE WHEN julianday(f.latest_item_date) > julianday('now') " +
		"THEN julianday('now') ELSE julianday(f.latest_item_date) END, " +
		"julianday(f.last_updated)) DESC"

	// Query feeds
	rows, err := db.conn.Query(feedsQuery, feedsArgs...)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to query feeds: %w", err)
	}
	defer rows.Close()

	feeds := []Feed{}
	feedURLMap := make(map[string]bool)

	for rows.Next() {
		feed := Feed{}
		err := rows.Scan(
			&feed.URL, &feed.Title, &feed.Description, scanNullableTime(&feed.LastUpdated), &feed.ETag,
			&feed.LastModified, scanNullableTime(&feed.LastFetchTime), scanNullableTime(&feed.LastSuccessfulFetch),
			&feed.ErrorCount, &feed.UserAgent, &feed.Type, &feed.ScrapeSelector,
			&feed.LastError, &feed.LatestItemDate, &feed.FeedJSON,
			scanNullableTime(&feed.NonResponsiveAt),
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to scan feed: %w", err)
		}
		feeds = append(feeds, feed)
		feedURLMap[feed.URL] = true
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("error iterating over feeds: %w", err)
	}

	// Query items for the found feeds
	items := make(map[string][]Item)
	if len(feeds) > 0 {
		var err error
		items, err = db.getItemsForFeeds(feedURLMap, start, end)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to get items: %w", err)
		}
	}

	return feeds, items, nil
}

// GetFeedsWithItemsByMaxAge gets feeds and their items within a specified age from now.
func (db *DB) GetFeedsWithItemsByMaxAge(maxAge time.Duration, feedURLs []string) ([]Feed, map[string][]Item, error) {
	end := time.Now()
	start := end.Add(-maxAge)
	return db.GetFeedsWithItemsByTimeRange(start, end, feedURLs)
}

// GetFeedsWithItemsMinimum gets ALL feeds and their items, applying a minimum items guarantee.
// For each feed:
//   - If the feed has >= minItemsPerFeed items within the timespan, return those items
//   - If the feed has < minItemsPerFeed items within the timespan, return minItemsPerFeed most recent items
//
// This ensures quiet/infrequently-updated feeds remain visible with recent items, while busy
// feeds show all items within the requested timespan.
//
// When minItemsPerFeed is 0, only items within the timespan are returned (no minimum guarantee).
func (db *DB) GetFeedsWithItemsMinimum(
	start, end time.Time, feedURLs []string, minItemsPerFeed int,
) ([]Feed, map[string][]Item, error) {
	// Optimization: when no minimum guarantee is requested, use the more efficient time-based query
	if minItemsPerFeed == 0 {
		return db.GetFeedsWithItemsByTimeRange(start, end, feedURLs)
	}

	// Get all feeds (optionally filtered by feedURLs list)
	feeds, err := db.getFeedsFiltered(feedURLs)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get feeds: %w", err)
	}

	if len(feeds) == 0 {
		return []Feed{}, make(map[string][]Item), nil
	}

	// Get items for each feed with minimum guarantee
	items := make(map[string][]Item)
	feedsWithItems := []Feed{}

	for i := range feeds {
		feedItems, err := db.getItemsForFeedWithMinimum(feeds[i].URL, start, end, minItemsPerFeed)
		if err != nil {
			logrus.Warnf("Failed to get items for feed %s: %v", feeds[i].URL, err)
			continue
		}

		if len(feedItems) > 0 {
			items[feeds[i].URL] = feedItems
			feedsWithItems = append(feedsWithItems, feeds[i])
		}
	}

	return feedsWithItems, items, nil
}

// GetFeedsByURLs gets all feeds for a specific set of URLs.
func (db *DB) GetFeedsByURLs(feedURLs []string) ([]Feed, error) {
	return db.getFeedsFiltered(feedURLs)
}

// getFeedsFiltered gets all feeds, optionally filtered by a list of URLs.
func (db *DB) getFeedsFiltered(feedURLs []string) ([]Feed, error) {
	query := `
		SELECT url, title, description, last_updated, etag, last_modified,
			last_fetch_time, last_successful_fetch, error_count, user_agent, type, scrape_selector,
			last_error, latest_item_date, feed_json, non_responsive_at
		FROM feeds
	`
	args := []interface{}{}

	if len(feedURLs) > 0 {
		placeholders := make([]string, len(feedURLs))
		for i, url := range feedURLs {
			placeholders[i] = "?"
			args = append(args, url)
		}
		// #nosec G202 - Only generated "?" placeholders are concatenated; every
		// URL is bound as a query argument. SQL has no way to parameterize a
		// variable-length IN list as a single value.
		query += " WHERE url IN (" + strings.Join(placeholders, ",") + ")"
	}

	// Cap future dates to now to prevent them from dominating sort order.
	// julianday() throughout for the reasons given in GetFeedsWithItemsByTimeRange.
	query += " ORDER BY COALESCE(" +
		"CASE WHEN julianday(latest_item_date) > julianday('now') " +
		"THEN julianday('now') ELSE julianday(latest_item_date) END, " +
		"julianday(last_updated)) DESC"

	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query feeds: %w", err)
	}
	defer rows.Close()

	feeds := []Feed{}
	for rows.Next() {
		feed := Feed{}
		err := rows.Scan(
			&feed.URL, &feed.Title, &feed.Description, scanNullableTime(&feed.LastUpdated), &feed.ETag,
			&feed.LastModified, scanNullableTime(&feed.LastFetchTime), scanNullableTime(&feed.LastSuccessfulFetch),
			&feed.ErrorCount, &feed.UserAgent, &feed.Type, &feed.ScrapeSelector,
			&feed.LastError, &feed.LatestItemDate, &feed.FeedJSON,
			scanNullableTime(&feed.NonResponsiveAt),
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan feed: %w", err)
		}
		feeds = append(feeds, feed)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over feeds: %w", err)
	}

	return feeds, nil
}

// getItemsForFeedWithMinimum gets items for a feed, ensuring at least minItems are returned.
// Returns MAX(items within timespan, minItems most recent items).
// This ensures active feeds show all new items, while quiet feeds still show recent history.
func (db *DB) getItemsForFeedWithMinimum(feedURL string, start, end time.Time, minItems int) ([]Item, error) {
	// First, get items within the timespan
	timespanQuery := fmt.Sprintf(`
		SELECT id, feed_url, guid, title, link, published_date, first_seen,
			content, summary, archived, item_json
		FROM items
		WHERE feed_url = ?
			AND %[1]s IS NOT NULL
			AND %[1]s >= julianday(?)
			AND %[1]s <= julianday(?)
		ORDER BY %[1]s DESC
	`, effectiveDateExpression)

	rows, err := db.conn.Query(timespanQuery, feedURL, formatDatabaseTime(start), formatDatabaseTime(end))
	if err != nil {
		return nil, fmt.Errorf("failed to query timespan items: %w", err)
	}
	defer rows.Close()

	items := []Item{}
	for rows.Next() {
		item := Item{}
		err := rows.Scan(
			&item.ID, &item.FeedURL, &item.GUID, &item.Title, &item.Link,
			scanNullableTime(&item.PublishedDate), &item.FirstSeen,
			&item.Content, &item.Summary, &item.Archived,
			&item.ItemJSON,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan timespan item: %w", err)
		}
		items = append(items, item)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over timespan items: %w", err)
	}

	// If we have enough items from the timespan, we're done
	if len(items) >= minItems {
		return items, nil
	}

	// Otherwise, get additional recent items to reach minItems
	// Query for recent items that we might not have already
	recentQuery := `
		SELECT id, feed_url, guid, title, link, published_date, first_seen,
			content, summary, archived, item_json
		FROM items
		WHERE feed_url = ?
		ORDER BY ` + effectiveDateExpression + ` DESC
		LIMIT ?
	`

	rows2, err := db.conn.Query(recentQuery, feedURL, minItems)
	if err != nil {
		return nil, fmt.Errorf("failed to query recent items: %w", err)
	}
	defer rows2.Close()

	// Build a map of GUIDs we already have from the timespan
	existingGUIDs := make(map[string]bool)
	for i := range items {
		existingGUIDs[items[i].GUID] = true
	}

	// Add recent items that aren't already in our list, up to minItems total
	needed := minItems - len(items)
	for rows2.Next() && needed > 0 {
		item := Item{}
		err := rows2.Scan(
			&item.ID, &item.FeedURL, &item.GUID, &item.Title, &item.Link,
			scanNullableTime(&item.PublishedDate), &item.FirstSeen,
			&item.Content, &item.Summary, &item.Archived,
			&item.ItemJSON,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan recent item: %w", err)
		}
		if !existingGUIDs[item.GUID] {
			items = append(items, item)
			needed--
		}
	}

	if err := rows2.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over recent items: %w", err)
	}

	return items, nil
}
