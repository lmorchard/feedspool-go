package renderer

import (
	"sort"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

// Sort modes for ordering feeds in the rendered site.
const (
	// SortRecency orders feeds by the age of their newest item, newest first.
	// This is the pre-#86 behavior.
	SortRecency = "recency"
	// SortActivity orders feeds by how overdue they are relative to their own
	// publishing rhythm, so a rare feed surfaces when it posts instead of
	// sinking behind feeds that update hourly.
	SortActivity = "activity"
)

// Activity sort tuning. These are defaults; WorkflowConfig can override the
// cadence clamp bounds.
const (
	// DefaultCadenceFloorDays and DefaultCadenceCeilingDays bound the cadence
	// used in the ratio. The floor stops a firehose (cadence near zero) from
	// producing an unbounded ratio; the ceiling stops a twice-yearly feed from
	// becoming permanently invisible by pinning its ratio near zero.
	DefaultCadenceFloorDays   = 1.0
	DefaultCadenceCeilingDays = 90.0

	// defaultFallbackCadenceDays is used for feeds with too little history to
	// estimate a cadence. It is roughly the median feed cadence measured across
	// a 452-feed spool, so a brand-new subscription that just posted ranks high
	// while a lone item from 2001 correctly sinks.
	defaultFallbackCadenceDays = 10.0
)

// ActivityParams controls how the activity ratio is computed.
type ActivityParams struct {
	CadenceFloorDays   float64
	CadenceCeilingDays float64
	FallbackCadence    float64
	// Now is the reference instant for item age. Zero means time.Now.
	Now time.Time
}

// defaultActivityParams returns the tuned defaults.
func defaultActivityParams() ActivityParams {
	return ActivityParams{
		CadenceFloorDays:   DefaultCadenceFloorDays,
		CadenceCeilingDays: DefaultCadenceCeilingDays,
		FallbackCadence:    defaultFallbackCadenceDays,
	}
}

// clampCadence bounds a cadence to the configured floor and ceiling.
func (p ActivityParams) clampCadence(days float64) float64 {
	floor := p.CadenceFloorDays
	ceiling := p.CadenceCeilingDays
	if floor <= 0 {
		floor = DefaultCadenceFloorDays
	}
	if ceiling < floor {
		ceiling = DefaultCadenceCeilingDays
	}
	if days < floor {
		return floor
	}
	if days > ceiling {
		return ceiling
	}
	return days
}

// activityRatio is how overdue a feed is relative to its own publishing
// rhythm: age of its newest item divided by its typical gap between items.
//
// The value is per-event, not a static quality score. A feed is promoted when
// it produces an item and decays as that item ages, so it surfaces on the day
// it posts and fades on its own afterwards.
//
// A feed with no items sorts last. Staleness is clamped at zero so a
// future-dated item cannot produce a negative ratio and jump the queue.
func activityRatio(cadence database.FeedCadence, items []database.Item,
	params ActivityParams,
) (float64, bool) {
	now := params.Now
	if now.IsZero() {
		now = time.Now()
	}

	newest := newestItemDate(items)
	if newest.IsZero() {
		return 0, false
	}

	ageDays := now.Sub(newest).Hours() / hoursPerDay
	if ageDays < 0 {
		ageDays = 0
	}

	cadenceDays := cadence.MedianGapDays
	if cadenceDays <= 0 {
		cadenceDays = params.FallbackCadence
	}
	if cadenceDays <= 0 {
		cadenceDays = defaultFallbackCadenceDays
	}

	return ageDays / params.clampCadence(cadenceDays), true
}

// hoursPerDay converts a time.Duration to days.
const hoursPerDay = 24.0

// newestItemDate returns the most recent effective date among the items, or the
// zero time when there are none with a usable date.
func newestItemDate(items []database.Item) time.Time {
	var newest time.Time
	for i := range items {
		date := items[i].EffectiveDate()
		if date.After(newest) {
			newest = date
		}
	}
	return newest
}

// sortFeedsByActivity orders feeds by ascending activity ratio: the most
// surprising newest item first. Feeds whose ratio cannot be computed keep their
// relative order at the end.
func sortFeedsByActivity(feeds []database.Feed, items map[string][]database.Item,
	cadences map[string]database.FeedCadence, params ActivityParams,
) []database.Feed {
	type scored struct {
		feed     database.Feed
		ratio    float64
		hasRatio bool
	}

	scores := make([]scored, len(feeds))
	for i := range feeds {
		feed := feeds[i]
		ratio, ok := activityRatio(cadences[feed.URL], items[feed.URL], params)
		scores[i] = scored{feed: feed, ratio: ratio, hasRatio: ok}
	}

	sort.SliceStable(scores, func(i, j int) bool {
		a, b := scores[i], scores[j]
		if a.hasRatio != b.hasRatio {
			// A feed with a computable ratio outranks one without.
			return a.hasRatio
		}
		if !a.hasRatio {
			// Neither has a ratio; preserve the incoming order.
			return false
		}
		return a.ratio < b.ratio
	})

	sorted := make([]database.Feed, len(scores))
	for i := range scores {
		sorted[i] = scores[i].feed
	}
	return sorted
}

// sortFeeds dispatches on the configured sort mode, defaulting to activity.
func sortFeeds(mode string, feeds []database.Feed, items map[string][]database.Item,
	cadences map[string]database.FeedCadence, params ActivityParams,
) []database.Feed {
	if mode == SortRecency {
		// The query already returns newest-item-first; leave it alone.
		return feeds
	}
	return sortFeedsByActivity(feeds, items, cadences, params)
}
