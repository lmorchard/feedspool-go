package renderer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sirupsen/logrus"

	configpkg "github.com/lmorchard/feedspool-go/internal/config"
	"github.com/lmorchard/feedspool-go/internal/database"
	"github.com/lmorchard/feedspool-go/internal/feedlist"
	"github.com/lmorchard/feedspool-go/internal/ids"
	"github.com/lmorchard/feedspool-go/internal/topics"
)

// WorkflowConfig holds all configuration for rendering operations.
type WorkflowConfig struct {
	MaxAge          string
	MaxFeedAge      string // Hard cutoff on a feed's newest item age (empty or "0" = disabled)
	Start           string
	End             string
	MinItemsPerFeed int // Minimum items to show per feed (0 = no minimum, use timespan only)
	MaxItemsPerFeed int // Maximum items to show per feed (0 = no limit)
	// Sort selects how feeds are ordered: SortActivity (default) or
	// SortRecency. Empty means SortActivity.
	Sort string
	// SiteOverrides carries per-site settings keyed by site slug, populated
	// only in directory mode. An override beats the global field of the same
	// name for that site; an empty override field inherits the global value.
	SiteOverrides map[string]configpkg.SiteOverride
	// ActivityFloorDays and ActivityCeilingDays bound the cadence used by the
	// activity ratio. Zero means use the package defaults.
	ActivityFloorDays      float64
	ActivityCeilingDays    float64
	FeedsPerPage           int     // Feeds per page for pagination (0 = no pagination)
	TopicMaxFeedRatio      float32 // Maximum ratio of items allowed from a single feed before rejecting the topic
	TopicMinDiversityCount int     // Min items before applying diversity ratio limit
	TopicGrowthMargin      int     // Items a topic must gain or lose in 24h to show as growing or fading (<= 0: default)
	OutputDir              string
	TemplatesDir           string
	AssetsDir              string
	FeedsFile              string
	Format                 string
	// SiteTitle overrides the title shown as each page's <title> and <h1>.
	// Empty means derive it from the feed list named by FeedsFile, falling
	// back to DefaultSiteTitle when there is no feed list at all. Directory
	// mode sets this from the title it already resolved for the index page,
	// so both modes share one fallback chain instead of computing their own.
	SiteTitle string
	// HasSiteIndex adds a back-link to the top-level multi-site index in page headers.
	HasSiteIndex bool
	Database     string
	Clean        bool
	// MigrationProgress reports any migration this run triggers. The renderer
	// opens its own connection, so without it "render" is the one user-facing
	// command that would still migrate in silence. nil is silent, which is
	// what tests and library callers want.
	MigrationProgress database.MigrationProgress
	// Quiet suppresses per-site progress output (the "Rendering feeds
	// from...", "Found N feeds...", "Open .../index.html..." lines).
	// Directory-mode callers that print their own summary set this so a
	// dozen sites don't each narrate their own render.
	Quiet bool
}

// Result summarizes what a single ExecuteWorkflow call produced. It feeds the
// multi-site index page.
type Result struct {
	FeedCount  int       // Feeds matching the time window and feed-list filter.
	ItemCount  int       // Items rendered, after min/max per-feed limits.
	NewestItem time.Time // Newest effective item date rendered; zero if no items.
}

// summarize computes a Result from the data about to be rendered.
func summarize(feeds []database.Feed, items map[string][]database.Item) *Result {
	result := &Result{FeedCount: len(feeds)}
	for i := range feeds {
		feedItems := items[feeds[i].URL]
		result.ItemCount += len(feedItems)
		for j := range feedItems {
			itemDate := feedItems[j].EffectiveDate()
			if itemDate.After(result.NewestItem) {
				result.NewestItem = itemDate
			}
		}
	}
	return result
}

// activityParams resolves the activity-sort tuning from the config, falling
// back to the package defaults for anything unset.
func (c *WorkflowConfig) activityParams() ActivityParams {
	params := defaultActivityParams()
	if c.ActivityFloorDays > 0 {
		params.CadenceFloorDays = c.ActivityFloorDays
	}
	if c.ActivityCeilingDays > 0 {
		params.CadenceCeilingDays = c.ActivityCeilingDays
	}
	return params
}

// stageRender prepares an isolated output directory for one render and takes
// the per-output lock.
//
// It returns the directory to render into, a cleanup that runs on return, and
// the resolved original directory (needed by the caller to swap into place
// afterwards). Pulled out of ExecuteWorkflow so the workflow's own body stays
// within the function-complexity budget.
func stageRender(config *WorkflowConfig) (renderDir, originalOutputDir string, cleanup func(), err error) {
	originalOutputDir = config.OutputDir

	// One render per output directory at a time. A second concurrent render
	// against the same directory would otherwise interleave with this one, and
	// both could publish a partial tree (#99).
	release, err := AcquireRenderLock(originalOutputDir)
	if err != nil {
		return "", "", nil, err
	}

	// Holding the lock means no other render can own a staging directory here,
	// so anything left is debris from a run that was killed. Sweep it before
	// creating a fresh one (#101).
	if err := CleanStaleStagingDirs(originalOutputDir); err != nil {
		release()
		return "", "", nil, err
	}

	renderDir, stagingCleanup, err := SetupStagingDir(config.Clean, originalOutputDir)
	if err != nil {
		release()
		return "", "", nil, err
	}

	config.OutputDir = renderDir

	cleanup = func() {
		stagingCleanup()
		config.OutputDir = originalOutputDir
		release()
	}
	return renderDir, originalOutputDir, cleanup, nil
}

// ExecuteWorkflow performs the complete render operation with the given configuration.
func ExecuteWorkflow(config *WorkflowConfig) (*Result, error) {
	renderDir, originalOutputDir, cleanup, err := stageRender(config)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	// Setup database
	db, err := database.New(config.Database)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}
	defer db.Close()

	// Set before IsInitialized, which is the call that migrates.
	db.SetMigrationProgress(config.MigrationProgress)
	if err := db.IsInitialized(); err != nil {
		return nil, fmt.Errorf("database not initialized: %w", err)
	}

	// Parse time window
	startTime, endTime, err := database.ParseTimeWindow(config.MaxAge, config.Start, config.End)
	if err != nil {
		return nil, fmt.Errorf("invalid time parameters: %w", err)
	}

	// Load feed URLs if specified
	feedURLs, listTitle, err := loadFeedURLs(config.FeedsFile, config.Format)
	if err != nil {
		return nil, err
	}

	// Create output directory
	if err := os.MkdirAll(config.OutputDir, configpkg.DefaultDirPerm); err != nil {
		return nil, fmt.Errorf("failed to create output directory: %w", err)
	}

	// Query data with minimum items per feed guarantee
	feeds, items, err := queryData(db, startTime, endTime, feedURLs, config.MinItemsPerFeed, config.Quiet)
	if err != nil {
		return nil, err
	}

	feeds, items, err = applyMaxFeedAge(config, feeds, items, endTime)
	if err != nil {
		return nil, err
	}

	if len(feeds) == 0 && !config.Quiet {
		logrus.Info("No feeds found matching criteria")
	}

	items = applyMaxItemsPerFeed(config, items)

	// Order feeds. The query returns newest-item-first, which is both the
	// recency order and the tiebreak for the activity order.
	if feeds, err = orderFeeds(db, config, feeds, items, endTime); err != nil {
		return nil, err
	}

	// Generate site. FormatTimeWindow is called once here rather than three
	// times inside generateSite, which is what the chrome struct buys.
	chrome := SiteChrome{
		SiteTitle:    resolveSiteTitle(config.SiteTitle, listTitle),
		TimeWindow:   FormatTimeWindow(startTime, endTime, config.MaxAge),
		GeneratedAt:  endTime,
		HasSiteIndex: config.HasSiteIndex,
	}
	if err := generateSite(config, feeds, items, chrome, feedURLs); err != nil {
		return nil, err
	}

	result := summarize(feeds, items)

	// Reaching here means the whole render succeeded, so publishing is safe.
	// A single-site render has no partial-failure mode: any error above
	// returned before this point. (Directory mode tracks per-site failures and
	// applies the same rule in sitegroup.RenderAll.)
	if config.Clean {
		if err := AtomicSwap(renderDir, originalOutputDir); err != nil {
			return nil, err
		}
	}

	return result, nil
}

// loadFeedURLs reads the feed list at feedsFile and returns its URLs together
// with a display title for the site built from it: the list's own title, or
// the filename base when the list carries none. A text list never carries a
// title, and neither does an OPML with no <head><title>. Returns an empty
// title when there is no feed list.
func loadFeedURLs(feedsFile, format string) (urls []string, title string, err error) {
	if feedsFile == "" {
		return nil, "", nil
	}

	var feedFormat feedlist.Format
	switch format {
	case "opml":
		feedFormat = feedlist.FormatOPML
	case "text":
		feedFormat = feedlist.FormatText
	default:
		return nil, "", fmt.Errorf("unsupported feed format: %s (must be 'opml' or 'text')", format)
	}

	feedList, err := feedlist.LoadFeedList(feedFormat, feedsFile)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load feed list: %w", err)
	}

	// OPMLFeedList.Title already trims surrounding whitespace, so a
	// whitespace-only <title> arrives here as empty and takes the fallback.
	title = feedList.Title()
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(feedsFile), filepath.Ext(feedsFile))
	}

	return feedList.GetURLs(), title, nil
}

// resolveSiteTitle picks the title for the pages about to be rendered:
// an explicit override from the caller, then the feed list's own title, then
// the fixed default. Terminating the chain here rather than in the templates
// means SiteTitle is never empty by render time, so no template needs a
// conditional.
func resolveSiteTitle(override, listTitle string) string {
	if override != "" {
		return override
	}
	if listTitle != "" {
		return listTitle
	}
	return DefaultSiteTitle
}

// applyMaxItemsPerFeed trims each feed's items to the configured maximum.
func applyMaxItemsPerFeed(config *WorkflowConfig, items map[string][]database.Item) map[string][]database.Item {
	if config.MaxItemsPerFeed <= 0 {
		return items
	}
	limited := limitItemsPerFeed(items, config.MaxItemsPerFeed)
	if !config.Quiet {
		logrus.Infof("Limited to maximum %d items per feed", config.MaxItemsPerFeed)
	}
	return limited
}

// parseMaxFeedAge parses MaxFeedAge ("", "0" -> 0, else a duration like "180d").
func parseMaxFeedAge(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" {
		return 0, nil
	}
	d, err := database.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("max-feed-age must be non-negative: %s", raw)
	}
	return d, nil
}

// applyMaxFeedAge drops feeds whose newest item is older than config.MaxFeedAge,
// preventing dormant feeds from surfacing old items via MinItemsPerFeed.
func applyMaxFeedAge(
	config *WorkflowConfig, feeds []database.Feed, items map[string][]database.Item, endTime time.Time,
) ([]database.Feed, map[string][]database.Item, error) {
	maxFeedAge, err := parseMaxFeedAge(config.MaxFeedAge)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid max-feed-age: %w", err)
	}
	if maxFeedAge <= 0 {
		return feeds, items, nil
	}

	kept, filteredItems, dropped := filterStaleFeeds(feeds, items, endTime.Add(-maxFeedAge))
	if dropped > 0 && !config.Quiet {
		logrus.Infof("Filtered out %d stale feed(s) older than %s", dropped, config.MaxFeedAge)
	}
	return kept, filteredItems, nil
}

func filterStaleFeeds(
	feeds []database.Feed, items map[string][]database.Item, cutoff time.Time,
) (kept []database.Feed, filteredItems map[string][]database.Item, dropped int) {
	kept = make([]database.Feed, 0, len(feeds))
	filteredItems = make(map[string][]database.Item, len(feeds))
	for i := range feeds {
		newest := newestItemDate(items[feeds[i].URL])
		if newest.IsZero() || newest.Before(cutoff) {
			dropped++
			continue
		}
		kept = append(kept, feeds[i])
		filteredItems[feeds[i].URL] = items[feeds[i].URL]
	}
	return kept, filteredItems, dropped
}

// orderFeeds applies the configured feed ordering. Recency mode returns the
// query's own order untouched; activity mode needs the per-feed cadences and
// reorders by how overdue each feed is relative to its rhythm.
func orderFeeds(db *database.DB, config *WorkflowConfig, feeds []database.Feed,
	items map[string][]database.Item, now time.Time,
) ([]database.Feed, error) {
	if config.Sort == SortRecency {
		return feeds, nil
	}

	cadences, err := db.GetFeedCadences()
	if err != nil {
		return nil, err
	}

	params := config.activityParams()
	params.Now = now
	ordered := sortFeeds(config.Sort, feeds, items, cadences, params)

	if !config.Quiet {
		logrus.Infof("Ordered %d feeds by activity", len(ordered))
	}
	return ordered, nil
}

func queryData(
	db *database.DB, startTime, endTime time.Time, feedURLs []string, minItemsPerFeed int, quiet bool,
) ([]database.Feed, map[string][]database.Item, error) {
	if !quiet {
		logrus.Infof("Rendering feeds from %s to %s...",
			startTime.Format("2006-01-02 15:04"), endTime.Format("2006-01-02 15:04"))
		if len(feedURLs) > 0 {
			logrus.Infof("Using %d feeds from feed list", len(feedURLs))
		}
		if minItemsPerFeed > 0 {
			logrus.Infof("Ensuring at least %d items per feed", minItemsPerFeed)
		}
	}

	feeds, items, err := db.GetFeedsWithItemsMinimum(startTime, endTime, feedURLs, minItemsPerFeed)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to query feeds and items: %w", err)
	}

	if !quiet {
		logrus.Infof("Found %d feeds with items", len(feeds))
	}
	return feeds, items, nil
}

// limitItemsPerFeed limits the number of items for each feed to the specified maximum.
func limitItemsPerFeed(items map[string][]database.Item, maxItems int) map[string][]database.Item {
	if maxItems <= 0 {
		return items
	}

	limited := make(map[string][]database.Item)
	for feedURL, feedItems := range items {
		if len(feedItems) <= maxItems {
			limited[feedURL] = feedItems
		} else {
			limited[feedURL] = feedItems[:maxItems]
		}
	}
	return limited
}

func generateSite(config *WorkflowConfig, feeds []database.Feed, items map[string][]database.Item,
	chrome SiteChrome, feedURLs []string,
) error {
	db, err := database.New(config.Database)
	if err != nil {
		return fmt.Errorf("failed to connect to database: %w", err)
	}
	defer db.Close()

	r := NewRenderer(config.TemplatesDir, config.AssetsDir)

	// Topics
	topicCtx, hasTopics := resolveSiteTopics(db, config, chrome, feedURLs)
	chrome.HasTopics = hasTopics

	// Fetch metadata and favicons
	metadata, feedFavicon := fetchMetadataAndFavicons(db, feeds, items)

	// Generate template context
	templateCtx := createTemplateContext(feeds, items, metadata, feedFavicon, chrome)

	// Calculate pagination info
	feedsPerPage := config.FeedsPerPage
	if feedsPerPage <= 0 {
		feedsPerPage = len(feeds) // Disable pagination
	}
	pages := splitFeedsIntoPages(templateCtx.Feeds, feedsPerPage)
	totalPages := len(pages)

	// Render main index file
	outputFile := filepath.Join(config.OutputDir, "index.html")
	if err := renderIndexFile(r, outputFile, templateCtx, totalPages, feedsPerPage); err != nil {
		return err
	}

	if err := writeOrRemoveTopicsFile(r, config, topicCtx); err != nil {
		return err
	}

	// Copy assets
	if err := r.CopyAssets(config.OutputDir); err != nil {
		return fmt.Errorf("failed to copy assets: %w", err)
	}

	feedsDir := filepath.Join(config.OutputDir, "feeds")

	// Render feed list page fragments (if pagination enabled)
	if totalPages > 1 {
		if err := renderFeedPages(r, feedsDir, templateCtx.Feeds, items, metadata,
			feedFavicon, chrome, feedsPerPage, config.Quiet); err != nil {
			return err
		}
	}

	// Render individual feed pages (only if feed.html template exists)
	feedTemplateExists := hasFeedTemplate(config.TemplatesDir)
	feedsGenerated := 0
	if feedTemplateExists {
		if err := renderIndividualFeeds(r, feedsDir, feeds, items, metadata,
			feedFavicon, chrome); err != nil {
			return err
		}
		feedsGenerated = len(feeds)
	}

	printSuccessMessage(feedsGenerated, feedTemplateExists, config.OutputDir, outputFile, config.Quiet)
	return nil
}

func resolveSiteTopics(
	db *database.DB, config *WorkflowConfig, chrome SiteChrome, feedURLs []string,
) (*TopicsTemplateContext, bool) {
	run, _ := db.GetLatestTopicRun(context.Background())
	if run == nil {
		return nil, false
	}
	topicCtx, rawItemsMap := BuildTopicsContext(db, run, chrome, config, feedURLs)
	if topicCtx == nil || len(topicCtx.Topics) == 0 {
		return nil, false
	}
	topicCtx.HasTopics = true
	FetchTopicMetadataAndFavicons(db, topicCtx, rawItemsMap)
	return topicCtx, true
}

func writeOrRemoveTopicsFile(r *Renderer, config *WorkflowConfig, topicCtx *TopicsTemplateContext) error {
	topicOutputFile := filepath.Join(config.OutputDir, "topics.html")
	if topicCtx != nil {
		return renderTopicsFile(r, topicOutputFile, topicCtx)
	}
	if err := os.Remove(topicOutputFile); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove stale topics file: %w", err)
	}
	return nil
}

func fetchMetadataAndFavicons(db *database.DB, feeds []database.Feed,
	items map[string][]database.Item,
) (metadata map[string]*database.URLMetadata, feedFavicon map[string]string) {
	metadata = make(map[string]*database.URLMetadata)
	for _, feedItems := range items {
		for i := range feedItems {
			if feedItems[i].Link != "" {
				if meta, err := db.GetMetadata(feedItems[i].Link); err == nil && meta != nil {
					metadata[feedItems[i].Link] = meta
				}
			}
		}
	}

	feedFavicon = make(map[string]string)
	for i := range feeds {
		if favicon, err := db.GetFeedFavicon(feeds[i].URL); err == nil && favicon != "" {
			feedFavicon[feeds[i].URL] = favicon
		}
	}

	return metadata, feedFavicon
}

func createTemplateContext(feeds []database.Feed, items map[string][]database.Item,
	metadata map[string]*database.URLMetadata, feedFavicon map[string]string,
	chrome SiteChrome,
) *TemplateContext {
	feedsWithIDs := make([]FeedWithID, len(feeds))
	for i := range feeds {
		feedsWithIDs[i] = FeedWithID{
			Feed: feeds[i],
			ID:   ids.FeedID(feeds[i].URL),
		}
	}

	return &TemplateContext{
		SiteChrome:  chrome,
		Feeds:       feedsWithIDs,
		Items:       items,
		Metadata:    metadata,
		FeedFavicon: feedFavicon,
	}
}

// BuildTopicsContext builds the template context for trending topics.
// If allowedFeedURLs is non-nil, only items from feeds in allowedFeedURLs are included.
func BuildTopicsContext(
	db *database.DB, run *database.TopicRun, chrome SiteChrome, config *WorkflowConfig, allowedFeedURLs []string,
) (ctx *TopicsTemplateContext, rawItemsMap map[int64][]*database.Item) {
	topicList, err := db.GetTopicsForRun(context.Background(), run.ID)
	if err != nil {
		return nil, nil
	}
	topicItemsMap, err := db.GetTopicItems(context.Background(), run.ID)
	if err != nil {
		return nil, nil
	}

	var allItemIDs []int64
	for _, ids := range topicItemsMap {
		allItemIDs = append(allItemIDs, ids...)
	}
	topicItemsData, err := db.GetItemsByIDs(allItemIDs)
	if err != nil {
		return nil, nil
	}

	var allowedSet map[string]bool
	if allowedFeedURLs != nil {
		allowedSet = make(map[string]bool, len(allowedFeedURLs))
		for _, url := range allowedFeedURLs {
			allowedSet[url] = true
		}
	}

	topicItemSlices := make(map[int64][]*database.Item)
	rejectedCount := 0
	for topicID, itemIDs := range topicItemsMap {
		slice, rejected := filterSingleTopicItems(itemIDs, topicItemsData, allowedSet, config)
		if rejected {
			rejectedCount++
			continue
		}
		topicItemSlices[topicID] = slice
	}

	if rejectedCount > 0 && !config.Quiet {
		logrus.Infof("Render filtered out %d topic(s) exceeding max single-feed ratio or with no items for site",
			rejectedCount)
	}

	// Filter out topics that were rejected and copy topics with updated item counts
	var cleanTopicList []*database.Topic
	for _, topic := range topicList {
		if slice, ok := topicItemSlices[topic.ID]; ok {
			topicCopy := *topic
			topicCopy.Score = float64(len(slice))
			cleanTopicList = append(cleanTopicList, &topicCopy)
		}
	}

	if len(cleanTopicList) == 0 {
		return nil, nil
	}

	ctx = &TopicsTemplateContext{
		SiteChrome: chrome,
		Run:        run,
		Topics:     cleanTopicList,
		GroupsMap:  make(map[int64][]TopicFeedGroup),
	}
	addTopicTrends(db, run, ctx, topicItemSlices, trendOptions(config, allowedSet))
	return ctx, topicItemSlices
}

// trendOptions carries the site's feed set (nil for the global page) and the
// configured growth margin into topics.LoadTrends.
func trendOptions(config *WorkflowConfig, allowedSet map[string]bool) topics.TrendOptions {
	return topics.TrendOptions{AllowedFeeds: allowedSet, GrowthMargin: config.TopicGrowthMargin}
}

// addTopicTrends fills the context's trend fields. Trends are computed over
// the site's own items (allowedSet; nil for the global page) so they agree
// with the item counts the page shows. A failure degrades to one ungrouped
// list rather than dropping the page.
func addTopicTrends(
	db *database.DB, run *database.TopicRun, ctx *TopicsTemplateContext,
	topicItemSlices map[int64][]*database.Item, opts topics.TrendOptions,
) {
	itemIDs := make(map[int64][]int64, len(topicItemSlices))
	for topicID, slice := range topicItemSlices {
		for _, item := range slice {
			itemIDs[topicID] = append(itemIDs[topicID], item.ID)
		}
	}
	topicTrends, err := topics.LoadTrends(context.Background(), db, run, ctx.Topics, itemIDs, opts)
	if err != nil {
		logrus.WithError(err).Warn("Could not compute topic trends; rendering topics without them")
		ctx.StatusGroups = []TopicStatusGroup{{Topics: ctx.Topics}}
		return
	}
	ctx.Trends = topicTrends
	ctx.StatusGroups = groupTopicsByStatus(ctx.Topics, topicTrends)
	ctx.StatusTally = statusTally(ctx.StatusGroups)
}

func filterSingleTopicItems(
	itemIDs []int64, topicItemsData map[int64]*database.Item, allowedSet map[string]bool, config *WorkflowConfig,
) ([]*database.Item, bool) {
	var slice []*database.Item
	feedCounts := make(map[string]int)

	for _, id := range itemIDs {
		if item, ok := topicItemsData[id]; ok {
			if allowedSet != nil && !allowedSet[item.FeedURL] {
				continue
			}
			slice = append(slice, item)
			feedCounts[item.FeedURL]++
		}
	}

	if len(slice) == 0 {
		return nil, true
	}

	if config.TopicMaxFeedRatio > 0 && len(slice) >= config.TopicMinDiversityCount {
		for _, count := range feedCounts {
			if float32(count)/float32(len(slice)) >= config.TopicMaxFeedRatio {
				return nil, true
			}
		}
	}

	return slice, false
}

// FetchTopicMetadataAndFavicons populates metadata, favicons, and feed groups for topics.
//
//nolint:cyclop
func FetchTopicMetadataAndFavicons(
	db *database.DB, topicCtx *TopicsTemplateContext, rawItemsMap map[int64][]*database.Item,
) {
	topicCtx.Metadata = make(map[string]*database.URLMetadata)

	feedURLs := make(map[string]bool)
	for _, itemsList := range rawItemsMap {
		for _, item := range itemsList {
			if item.Link != "" {
				if meta, err := db.GetMetadata(item.Link); err == nil && meta != nil {
					topicCtx.Metadata[item.Link] = meta
				}
			}
			if item.FeedURL != "" {
				feedURLs[item.FeedURL] = true
			}
		}
	}

	feedFavicon := make(map[string]string)
	feedTitles := make(map[string]string)
	for feedURL := range feedURLs {
		if favicon, err := db.GetFeedFavicon(feedURL); err == nil && favicon != "" {
			feedFavicon[feedURL] = favicon
		}
		if feed, err := db.GetFeed(feedURL); err == nil && feed != nil {
			feedTitles[feedURL] = feed.Title
		}
	}

	// Now that we have titles and favicons, populate the GroupsMap
	for topicID, itemsList := range rawItemsMap {
		// Group items by feed URL
		groups := make(map[string]*TopicFeedGroup)
		for _, item := range itemsList {
			group, ok := groups[item.FeedURL]
			if !ok {
				group = &TopicFeedGroup{
					FeedURL: item.FeedURL,
					Title:   feedTitles[item.FeedURL],
					Favicon: feedFavicon[item.FeedURL],
				}
				groups[item.FeedURL] = group
			}
			group.Items = append(group.Items, item)
		}

		// Convert map to slice and sort deterministically
		slice := make([]TopicFeedGroup, 0, len(groups))
		for _, group := range groups {
			slice = append(slice, *group)
		}
		sort.Slice(slice, func(i, j int) bool {
			if len(slice[i].Items) != len(slice[j].Items) {
				return len(slice[i].Items) > len(slice[j].Items)
			}
			if slice[i].Title != slice[j].Title {
				return slice[i].Title < slice[j].Title
			}
			return slice[i].FeedURL < slice[j].FeedURL
		})
		topicCtx.GroupsMap[topicID] = slice
	}
}

// RenderGlobalTopics renders the top-level topics.html page for multi-site directory builds.
func RenderGlobalTopics(config *WorkflowConfig, chrome SiteChrome) (bool, error) {
	db, err := database.New(config.Database)
	if err != nil {
		removeStaleTopicsFile(config.OutputDir)
		return false, fmt.Errorf("failed to connect to database for global topics: %w", err)
	}
	defer db.Close()

	run, err := db.GetLatestTopicRun(context.Background())
	if err != nil {
		removeStaleTopicsFile(config.OutputDir)
		return false, fmt.Errorf("failed to query latest topic run: %w", err)
	}
	if run == nil {
		removeStaleTopicsFile(config.OutputDir)
		return false, nil
	}

	topicCtx, rawItemsMap := BuildTopicsContext(db, run, chrome, config, nil)
	if topicCtx == nil || len(topicCtx.Topics) == 0 {
		removeStaleTopicsFile(config.OutputDir)
		return false, nil
	}

	chrome.HasTopics = true
	topicCtx.HasTopics = true

	FetchTopicMetadataAndFavicons(db, topicCtx, rawItemsMap)

	r := NewRenderer(config.TemplatesDir, config.AssetsDir)
	topicOutputFile := filepath.Join(config.OutputDir, "topics.html")
	if err := renderTopicsFile(r, topicOutputFile, topicCtx); err != nil {
		removeStaleTopicsFile(config.OutputDir)
		return false, err
	}

	if err := r.CopyAssets(config.OutputDir); err != nil {
		removeStaleTopicsFile(config.OutputDir)
		return false, fmt.Errorf("failed to copy assets for global topics: %w", err)
	}

	return true, nil
}

func removeStaleTopicsFile(dir string) {
	topicOutputFile := filepath.Join(dir, "topics.html")
	_ = os.Remove(topicOutputFile)
}

func renderIndexFile(r *Renderer, outputFile string, templateCtx *TemplateContext, totalPages, feedsPerPage int) error {
	// Wrap context with pagination info for template
	type IndexContext struct {
		*TemplateContext
		TotalPages   int
		FeedsPerPage int
	}

	indexContext := &IndexContext{
		TemplateContext: templateCtx,
		TotalPages:      totalPages,
		FeedsPerPage:    feedsPerPage,
	}

	file, err := os.Create(outputFile)
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	defer file.Close()

	if err := r.Render(file, "index.html", indexContext); err != nil {
		return fmt.Errorf("failed to render template: %w", err)
	}

	return nil
}

func renderTopicsFile(r *Renderer, outputFile string, topicCtx *TopicsTemplateContext) error {
	file, err := os.Create(outputFile)
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	defer file.Close()

	if err := r.Render(file, "topics.html", topicCtx); err != nil {
		return fmt.Errorf("failed to render template: %w", err)
	}
	return nil
}

// splitFeedsIntoPages divides feeds into pages of the specified size.
// Returns a slice of feed slices, one per page.
func splitFeedsIntoPages(feeds []FeedWithID, pageSize int) [][]FeedWithID {
	if pageSize <= 0 {
		return [][]FeedWithID{feeds} // No pagination
	}

	var pages [][]FeedWithID
	for i := 0; i < len(feeds); i += pageSize {
		end := i + pageSize
		if end > len(feeds) {
			end = len(feeds)
		}
		pages = append(pages, feeds[i:end])
	}
	return pages
}

// renderFeedPages renders paginated feed list pages in feeds/page-N.html.
func renderFeedPages(r *Renderer, feedsDir string, feeds []FeedWithID,
	items map[string][]database.Item, metadata map[string]*database.URLMetadata,
	feedFavicon map[string]string, chrome SiteChrome,
	feedsPerPage int, quiet bool,
) error {
	if err := os.MkdirAll(feedsDir, configpkg.DefaultDirPerm); err != nil {
		return fmt.Errorf("failed to create feeds directory: %w", err)
	}

	pages := splitFeedsIntoPages(feeds, feedsPerPage)
	totalPages := len(pages)

	for pageNum, pageFeeds := range pages {
		pageContext := &PageTemplateContext{
			SiteChrome:  chrome,
			Feeds:       pageFeeds,
			Items:       items, // Full items map (feeds reference what they need)
			Metadata:    metadata,
			FeedFavicon: feedFavicon,
			PageNumber:  pageNum + 1, // 1-indexed
			TotalPages:  totalPages,
		}

		pageFile := filepath.Join(feedsDir, fmt.Sprintf("page-%d.html", pageNum+1))
		file, err := os.Create(pageFile)
		if err != nil {
			return fmt.Errorf("failed to create page file %s: %w", pageFile, err)
		}

		err = r.Render(file, "feed-list-page.html", pageContext)
		file.Close() // Close immediately to avoid defer accumulation

		if err != nil {
			return fmt.Errorf("failed to render page %d: %w", pageNum+1, err)
		}
	}

	if !quiet {
		logrus.Infof("Generated %d feed list pages", totalPages)
	}

	return nil
}

func renderIndividualFeeds(r *Renderer, feedsDir string, feeds []database.Feed,
	items map[string][]database.Item, metadata map[string]*database.URLMetadata,
	feedFavicon map[string]string, chrome SiteChrome,
) error {
	if err := os.MkdirAll(feedsDir, configpkg.DefaultDirPerm); err != nil {
		return fmt.Errorf("failed to create feeds directory: %w", err)
	}

	for i := range feeds {
		feed := &feeds[i]
		feedItems := items[feed.URL]
		if len(feedItems) == 0 {
			continue
		}

		if err := renderSingleFeed(r, feedsDir, feed, feedItems, metadata,
			feedFavicon[feed.URL], chrome); err != nil {
			return err
		}
	}

	return nil
}

func renderSingleFeed(r *Renderer, feedsDir string, feed *database.Feed,
	feedItems []database.Item, metadata map[string]*database.URLMetadata,
	favicon string, chrome SiteChrome,
) error {
	feedID := ids.FeedID(feed.URL)
	feedContext := &FeedTemplateContext{
		SiteChrome:  chrome,
		Feed:        *feed,
		Items:       feedItems,
		Metadata:    metadata,
		FeedFavicon: favicon,
		FeedID:      feedID,
	}

	feedFile := filepath.Join(feedsDir, fmt.Sprintf("%s.html", feedID))
	file, err := os.Create(feedFile)
	if err != nil {
		return fmt.Errorf("failed to create feed file %s: %w", feedFile, err)
	}
	defer file.Close()

	if err := r.Render(file, "feed.html", feedContext); err != nil {
		return fmt.Errorf("failed to render feed template for %s: %w", feed.Title, err)
	}

	return nil
}

// FormatTimeWindow describes the render window for display: the configured
// max-age string when set, or the resolved start/end times otherwise.
// Exported so other packages that render related pages (such as the
// multi-site index) can describe the same window without duplicating this
// formatting and risking disagreement with the per-site pages.
func FormatTimeWindow(startTime, endTime time.Time, maxAge string) string {
	if maxAge != "" {
		return fmt.Sprintf("Last %s", maxAge)
	}
	return fmt.Sprintf("From %s to %s",
		startTime.Format("2006-01-02 15:04"), endTime.Format("2006-01-02 15:04"))
}

func hasFeedTemplate(templatesDir string) bool {
	// If no custom template directory specified, embedded templates always have feed.html
	if templatesDir == "" {
		return true
	}

	// Check if feed.html exists in custom template directory
	feedTemplatePath := filepath.Join(templatesDir, "feed.html")
	_, err := os.Stat(feedTemplatePath)
	return err == nil
}

func printSuccessMessage(feedCount int, feedTemplateExists bool, outputDir, outputFile string, quiet bool) {
	if quiet {
		return
	}
	if feedCount > 0 {
		logrus.Infof("Generated %d individual feed pages", feedCount)
		logrus.Infof("Multi-page site generated successfully in: %s", outputDir)
	} else {
		logrus.Infof("Single-page site generated successfully in: %s", outputDir)
		if feedTemplateExists {
			logrus.Info("(no feeds matched - no individual feed pages to generate)")
		} else {
			logrus.Info("(feed.html template not found - skipped individual feed pages)")
		}
	}
	logrus.Infof("Open %s in your browser to view the site", outputFile)
}
