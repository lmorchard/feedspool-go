package renderer

import (
	"database/sql"
	"testing"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

// These tests cover the activity ordering from issue #86: feeds are sorted by
// how overdue they are relative to their own publishing rhythm, so a quiet feed
// surfaces when it posts instead of sinking behind feeds that update hourly.

const hoursPerDayTest = 24.0

// Feed URLs reused across these tests.
const (
	testDormantURL = "https://example.com/dormant"
	testDailyURL   = "https://example.com/daily"
	testMonthlyURL = "https://example.com/threeMonths"
	testEmptyURL   = "https://example.com/empty"
	testQuietURL   = "https://example.com/quiet"
	testNewestURL  = "https://example.com/newest"
	testOlderURL   = "https://example.com/older"
	testRareURL    = "https://example.com/rare"
)

// testParams builds activity params with a fixed reference instant so the
// ratios are deterministic.
func testParams(now time.Time) ActivityParams {
	params := defaultActivityParams()
	params.Now = now
	return params
}

// makeItems builds a feed's item slice from ages measured in days back from now.
func makeItems(now time.Time, agesInDays ...float64) []database.Item {
	items := make([]database.Item, len(agesInDays))
	for i, age := range agesInDays {
		items[i] = database.Item{
			PublishedDate: now.Add(-time.Duration(age * hoursPerDayTest * float64(time.Hour))),
		}
	}
	return items
}

// ratioFor computes the ratio for one synthetic feed.
func ratioFor(t *testing.T, now time.Time, cadence database.FeedCadence, ageDays float64) float64 {
	t.Helper()
	ratio, ok := activityRatio(cadence, makeItems(now, ageDays), testParams(now))
	if !ok {
		t.Fatal("activityRatio reported no ratio for a feed with items")
	}
	return ratio
}

func TestActivityRatioPromotesRareFeedOverFirehose(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// A monthly feed that posted an hour ago.
	rare := ratioFor(t, now, database.FeedCadence{MedianGapDays: 30}, 1.0/24.0)
	// A firehose that posts hourly, which last posted an hour ago.
	firehose := ratioFor(t, now, database.FeedCadence{MedianGapDays: 1.0 / 24.0}, 1.0/24.0)

	if rare >= firehose {
		t.Errorf("rare feed ratio %.4f should sort ahead of firehose ratio %.4f", rare, firehose)
	}
}

func TestActivityRatioClampsFutureItemsToZero(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// An item dated in the future must not produce a negative ratio and jump
	// ahead of feeds that legitimately just posted.
	ratio := ratioFor(t, now, database.FeedCadence{MedianGapDays: 10}, -5)
	if ratio < 0 {
		t.Errorf("ratio = %v, want >= 0 for a future-dated item", ratio)
	}
}

func TestActivityRatioClampsCadence(t *testing.T) {
	params := defaultActivityParams()

	if got := params.clampCadence(0.001); got != DefaultCadenceFloorDays {
		t.Errorf("clampCadence(0.001) = %v, want floor %v", got, DefaultCadenceFloorDays)
	}
	if got := params.clampCadence(10_000); got != DefaultCadenceCeilingDays {
		t.Errorf("clampCadence(10000) = %v, want ceiling %v", got, DefaultCadenceCeilingDays)
	}
	if got := params.clampCadence(30); got != 30 {
		t.Errorf("clampCadence(30) = %v, want 30 unchanged", got)
	}
}

func TestActivityRatioFallsBackWithoutCadence(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// No cadence estimate: the fallback should be used rather than dividing by
	// zero or dropping the feed.
	ratio, ok := activityRatio(database.FeedCadence{}, makeItems(now, 5), testParams(now))
	if !ok {
		t.Fatal("activityRatio reported no ratio for a feed with items")
	}
	want := 5 / defaultFallbackCadenceDays
	if diff := ratio - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("ratio = %v, want %v (fallback cadence)", ratio, want)
	}
}

func TestActivityRatioReportsNothingWithoutItems(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	if _, ok := activityRatio(
		database.FeedCadence{MedianGapDays: 10}, nil, testParams(now),
	); ok {
		t.Error("activityRatio reported a ratio for a feed with no items")
	}
}

func TestSortFeedsByActivityOrdersByRatio(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// testMonthlyURL: 90d cadence, posted today -> smallest ratio, should lead.
	// testDailyURL: 1d cadence, posted a day ago.
	// testDormantURL: 10d cadence, silent 100 days -> largest ratio, trails.
	feeds := []database.Feed{
		{URL: testDormantURL},
		{URL: testDailyURL},
		{URL: testMonthlyURL},
	}
	items := map[string][]database.Item{
		testDormantURL: makeItems(now, 100),
		testDailyURL:   makeItems(now, 1),
		testMonthlyURL: makeItems(now, 1),
	}
	cadences := map[string]database.FeedCadence{
		testDormantURL: {MedianGapDays: 10},
		testDailyURL:   {MedianGapDays: 1},
		testMonthlyURL: {MedianGapDays: 90},
	}

	sorted := sortFeedsByActivity(feeds, items, cadences, testParams(now))

	want := []string{testMonthlyURL, testDailyURL, testDormantURL}
	for i := range want {
		if sorted[i].URL != want[i] {
			t.Errorf("position %d = %s, want %s", i, sorted[i].URL, want[i])
			break
		}
	}
}

func TestSortFeedsByActivityPutsItemlessFeedsLast(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	feeds := []database.Feed{
		{URL: testEmptyURL},
		{URL: testQuietURL},
	}
	items := map[string][]database.Item{
		testQuietURL: makeItems(now, 20),
	}
	cadences := map[string]database.FeedCadence{
		testQuietURL: {MedianGapDays: 10},
	}

	sorted := sortFeedsByActivity(feeds, items, cadences, testParams(now))

	if sorted[0].URL != testQuietURL {
		t.Errorf("first feed = %s, want the feed with items", sorted[0].URL)
	}
	if sorted[len(sorted)-1].URL != testEmptyURL {
		t.Errorf("last feed = %s, want the feed without items", sorted[len(sorted)-1].URL)
	}
}

func TestSortFeedsRecencyModeLeavesOrderAlone(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// The query already returns newest-first, so recency mode must not reorder.
	feeds := []database.Feed{
		{URL: testNewestURL},
		{URL: testOlderURL},
	}
	items := map[string][]database.Item{
		testNewestURL: makeItems(now, 1),
		testOlderURL:  makeItems(now, 2),
	}

	sorted := sortFeeds(SortRecency, feeds, items, nil, testParams(now))

	if sorted[0].URL != testNewestURL {
		t.Errorf("recency mode reordered feeds: first = %s", sorted[0].URL)
	}
}

func TestSortFeedsDefaultsToActivity(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// Empty mode means activity, which reorders this pair away from input order.
	feeds := []database.Feed{
		{URL: testDormantURL},
		{URL: testRareURL},
	}
	items := map[string][]database.Item{
		testDormantURL: makeItems(now, 100),
		testRareURL:    makeItems(now, 1),
	}
	cadences := map[string]database.FeedCadence{
		testDormantURL: {MedianGapDays: 5},
		testRareURL:    {MedianGapDays: 30},
	}

	sorted := sortFeeds("", feeds, items, cadences, testParams(now))

	if sorted[0].URL != testRareURL {
		t.Errorf("first feed = %s, want the rare feed promoted", sorted[0].URL)
	}
}

func TestNewestItemDateUsesEffectiveDate(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// An item with no published date falls back to first_seen.
	items := []database.Item{
		{FirstSeen: sql.NullTime{Time: now.Add(-48 * time.Hour), Valid: true}},
		{PublishedDate: now.Add(-1 * time.Hour)},
	}

	newest := newestItemDate(items)
	if !newest.Equal(now.Add(-1 * time.Hour)) {
		t.Errorf("newestItemDate = %v, want %v", newest, now.Add(-1*time.Hour))
	}
}

// TestActivityParamsResolvesOverrides pins the config plumbing: unset values
// fall back to the package defaults rather than zeroing the clamp.
func TestActivityParamsResolvesOverrides(t *testing.T) {
	config := &WorkflowConfig{}

	params := config.activityParams()
	if params.CadenceFloorDays != DefaultCadenceFloorDays {
		t.Errorf("CadenceFloorDays = %v, want default %v", params.CadenceFloorDays, DefaultCadenceFloorDays)
	}
	if params.CadenceCeilingDays != DefaultCadenceCeilingDays {
		t.Errorf("CadenceCeilingDays = %v, want default %v",
			params.CadenceCeilingDays, DefaultCadenceCeilingDays)
	}

	config.ActivityFloorDays = 2
	config.ActivityCeilingDays = 45
	params = config.activityParams()
	if params.CadenceFloorDays != 2 {
		t.Errorf("CadenceFloorDays = %v, want 2", params.CadenceFloorDays)
	}
	if params.CadenceCeilingDays != 45 {
		t.Errorf("CadenceCeilingDays = %v, want 45", params.CadenceCeilingDays)
	}
}
