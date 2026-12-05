package database

import (
	"fmt"
	"sort"
)

// FeedCadence summarizes how often a feed publishes, used to order feeds by
// activity rather than raw recency (issue #86).
type FeedCadence struct {
	// MedianGapDays is the median interval between consecutive item dates.
	// Zero when the feed has too little history to say.
	MedianGapDays float64
	// SampleCount is how many distinct item dates the estimate is based on.
	SampleCount int
}

// CadenceWindow caps how many of a feed's most recent items feed the estimate.
// A long-running daily feed has hundreds of items; the recent ones describe its
// current rhythm, and the window keeps the query cost flat as history grows.
const cadenceWindow = 20

// MinCadenceSamples is the number of distinct item dates needed before a median
// gap is trustworthy. Two dates yield a single gap, which one double-post would
// distort.
const MinCadenceSamples = 3

// GetFeedCadences returns a cadence estimate per feed.
//
// Only live (non-archived) items with a usable date are considered.
//
// The median rather than the mean, because one burst of catch-up posts moves a
// mean badly and a median hardly at all. SQLite has no median aggregate, so the
// gaps come back individually and the median is taken here.
//
// Duplicate dates are collapsed before the gaps are measured: 50 feeds in a
// representative database carry repeated published_date values from bulk
// imports, and a zero-length gap would otherwise drag the median toward zero
// and make a quiet feed look like a firehose.
func (db *DB) GetFeedCadences() (map[string]FeedCadence, error) {
	// The window function narrows each feed to its recent items; DISTINCT then
	// collapses same-day posts before LAG measures the interval between them.
	query := fmt.Sprintf(`
		WITH ranked AS (
			SELECT feed_url,
				%s AS d,
				ROW_NUMBER() OVER (
					PARTITION BY feed_url
					ORDER BY %[1]s DESC
				) AS rn
			FROM items
			WHERE archived = 0 AND %[1]s IS NOT NULL
		),
		recent AS (
			SELECT DISTINCT feed_url, d FROM ranked WHERE rn <= %d
		)
		SELECT feed_url, d,
			d - LAG(d) OVER (PARTITION BY feed_url ORDER BY d) AS gap
		FROM recent
		ORDER BY feed_url, d
	`, effectiveDateExpression, cadenceWindow)

	rows, err := db.conn.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query feed cadences: %w", err)
	}
	defer func() { _ = rows.Close() }()

	gapsByFeed := make(map[string][]float64)
	samplesByFeed := make(map[string]int)
	for rows.Next() {
		var feedURL string
		var date float64
		var gap *float64
		if err := rows.Scan(&feedURL, &date, &gap); err != nil {
			return nil, fmt.Errorf("failed to scan feed cadence: %w", err)
		}
		samplesByFeed[feedURL]++
		if gap != nil && *gap > 0 {
			gapsByFeed[feedURL] = append(gapsByFeed[feedURL], *gap)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating feed cadences: %w", err)
	}

	cadences := make(map[string]FeedCadence, len(samplesByFeed))
	for feedURL, samples := range samplesByFeed {
		cadence := FeedCadence{SampleCount: samples}
		if samples >= MinCadenceSamples {
			cadence.MedianGapDays = median(gapsByFeed[feedURL])
		}
		cadences[feedURL] = cadence
	}
	return cadences, nil
}

// median returns the middle value of the slice, or 0 when it is empty.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]float64, len(values))
	copy(sorted, values)
	sort.Float64s(sorted)

	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}
