package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/lmorchard/feedspool-go/internal/config"
	"github.com/lmorchard/feedspool-go/internal/renderer"
	"github.com/lmorchard/feedspool-go/internal/sitegroup"
	"github.com/spf13/cobra"
)

var (
	renderMaxAge                 string
	renderMaxFeedAge             string
	renderStart                  string
	renderEnd                    string
	renderOutput                 string
	renderTemplates              string
	renderAssets                 string
	renderFeeds                  string
	renderFormat                 string
	renderClean                  bool
	renderMinItemsPerFeed        int
	renderMaxItemsPerFeed        int
	renderFeedsPerPage           int
	renderFeedsSort              string
	renderTopicMaxFeedRatio      float32
	renderTopicMinDiversityCount int
	renderTopicGrowthMargin      int
	renderFeedsDir               string
)

var renderCmd = &cobra.Command{
	Use:   "render",
	Short: "Generate static HTML site from feeds",
	Long: `Generate a static HTML site from feed data using customizable templates.

Time filtering options:
  --max-age 24h                     # Show feeds updated in last 24 hours
  --start 2023-01-01T00:00:00Z      # Explicit start time (RFC3339)
  --end 2023-12-31T23:59:59Z        # Explicit end time (RFC3339)

Item count per feed:
  --min-items-per-feed 5            # Show at least 5 items per feed (default: 0 = use timespan only)
                                    # Ensures quiet feeds remain visible even if outside timespan
  --max-items-per-feed 30           # Show at most 30 items per feed (default: 0 = no limit)
                                    # Useful for preventing browser crashes on feeds with many items

Feed filtering:
  --feeds feeds.txt --format text   # Use feeds from text file
  --feeds feeds.opml --format opml  # Use feeds from OPML file

Customization:
  --templates ./custom-templates    # Use custom templates directory
  --assets ./custom-assets          # Use custom static assets directory
  --output ./site                   # Output directory (default: ./build)
  --clean                          # Remove output directory before building

The command generates an index.html file with all matching feeds and their items
grouped underneath. Static assets (CSS, JS) are copied to the output directory.

Use 'feedspool init --extract-templates' to extract default templates for customization.`,
	RunE: runRender,
}

func init() {
	renderCmd.Flags().StringVar(&renderMaxAge, "max-age", "", "Show feeds updated within duration (e.g., 24h, 7d)")
	renderCmd.Flags().StringVar(&renderMaxFeedAge, "max-feed-age", "",
		"Exclude feeds whose newest item is older than duration (e.g., 180d; 0 = disable)")
	renderCmd.Flags().StringVar(&renderStart, "start", "", "Start time (RFC3339 format)")
	renderCmd.Flags().StringVar(&renderEnd, "end", "", "End time (RFC3339 format)")
	renderCmd.Flags().IntVar(&renderMinItemsPerFeed, "min-items-per-feed", -1,
		"Minimum items to show per feed (-1 = use config default, 0 = use timespan only)")
	renderCmd.Flags().IntVar(&renderMaxItemsPerFeed, "max-items-per-feed", -1,
		"Maximum items to show per feed (-1 = use config default, 0 = no limit)")
	renderCmd.Flags().IntVar(&renderFeedsPerPage, "feeds-per-page", -1,
		"Feeds per page for pagination (-1 = use config default, 0 = disable pagination)")
	renderCmd.Flags().StringVar(&renderFeedsSort, "feeds-sort", "",
		"How to order feeds: activity (default) or recency (empty = use config default)")
	renderCmd.Flags().Float32Var(&renderTopicMaxFeedRatio, "topic-max-feed-ratio", -1.0,
		"Max ratio of items from one feed before topic is rejected (-1 = use config default)")
	renderCmd.Flags().IntVar(&renderTopicMinDiversityCount, "topic-min-diversity-count", -1,
		"Min items in a topic before applying diversity limits (-1 = use config default)")
	renderCmd.Flags().IntVar(&renderTopicGrowthMargin, "topic-growth-margin", 0,
		"Items a topic must gain or lose in 24h to show as growing or fading (0 = topics.growth_margin)")
	renderCmd.Flags().StringVar(&renderOutput, "output", defaultOutputDir, "Output directory")
	renderCmd.Flags().StringVar(&renderTemplates, "templates", "", "Custom templates directory")
	renderCmd.Flags().StringVar(&renderAssets, "assets", "", "Custom assets directory")
	renderCmd.Flags().StringVar(&renderFeeds, "feeds", "", "Feed list file")
	renderCmd.Flags().StringVar(&renderFormat, "format", defaultFormat, "Feed list format (opml or text)")
	renderCmd.Flags().BoolVar(&renderClean, "clean", false, "Remove output directory before building")
	renderCmd.Flags().StringVar(&renderFeedsDir, "feeds-dir", "",
		"Directory of OPML/text feed lists; builds one site per list plus an index")

	// Note: Config file values are loaded through the Config struct, not viper bindings

	rootCmd.AddCommand(renderCmd)
}

func runRender(cmd *cobra.Command, _ []string) error {
	cfg := GetConfig()
	if err := cfg.Validate(); err != nil {
		return err
	}

	// Build configuration from flags and config file.
	renderConfig := buildRenderConfig(cmd, cfg)

	// An explicit --feeds overrides a configured feedlist.dir; combining it
	// with the --feeds-dir flag is a contradiction.
	if renderFeedsDir != "" && renderFeeds != "" {
		return errors.New("--feeds-dir cannot be combined with --feeds")
	}

	feedsDir := renderFeedsDir
	if feedsDir == "" && renderFeeds == "" && cfg.HasFeedListDir() {
		feedsDir = cfg.FeedList.Dir
	}

	// Validate configuration before anything destructive (e.g. --clean) runs,
	// in either single-list or directory mode.
	if err := validateRenderConfig(renderConfig); err != nil {
		return err
	}

	if feedsDir != "" {
		return runDirRender(feedsDir, renderConfig)
	}

	// Execute the render operation.
	_, err := renderer.ExecuteWorkflow(renderConfig)
	return err
}

func runDirRender(dir string, renderConfig *renderer.WorkflowConfig) error {
	// The per-site FeedsFile is set by sitegroup; clear any inherited value.
	renderConfig.FeedsFile = ""

	summary, err := sitegroup.RenderAll(dir, renderConfig)
	if err != nil {
		return err
	}

	printDirRenderSummary(summary, renderConfig.OutputDir)

	if summary.HasFailures() {
		return sitegroup.ErrPartialFailure
	}
	return nil
}

// printDirRenderSummary prints the user-facing summary of a directory-mode
// render: one line per site (or its failure), a pruned-directory line when
// anything was actually pruned, and a closing pointer at the top-level
// index. Per-site ExecuteWorkflow progress output is suppressed via
// WorkflowConfig.Quiet, so this is the only confirmation the user sees.
func printDirRenderSummary(summary *sitegroup.RenderSummary, outputDir string) {
	logrus.Infof("Generated %d %s in %s", len(summary.Sites),
		pluralize(len(summary.Sites), "site", "sites"), outputDir)

	slugWidth := 0
	for i := range summary.Sites {
		if l := len(summary.Sites[i].Slug); l > slugWidth {
			slugWidth = l
		}
	}

	for i := range summary.Sites {
		s := &summary.Sites[i]
		if s.Err != nil {
			logrus.Warnf("  %-*s failed to render: %v", slugWidth, s.Slug, s.Err)
			continue
		}
		logrus.Infof("  %-*s %d %s, %d %s", slugWidth, s.Slug,
			s.FeedCount, pluralize(s.FeedCount, "feed", "feeds"),
			s.ItemCount, pluralize(s.ItemCount, "item", "items"))
	}

	switch len(summary.Removed) {
	case 0:
		// Nothing pruned; no line to print.
	case 1:
		logrus.Infof("Pruned 1 stale site directory: %s", summary.Removed[0])
	default:
		logrus.Infof("Pruned %d stale site directories: %s",
			len(summary.Removed), strings.Join(summary.Removed, ", "))
	}

	logrus.Infof("Open %s in your browser to view the site", filepath.Join(outputDir, "index.html"))
}

// pluralize returns singular when n is exactly 1, and plural otherwise.
func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// applyTopicRenderFlags overrides the topics-page settings given on the
// command line; unset flags keep the config values.
func applyTopicRenderFlags(renderConfig *renderer.WorkflowConfig) {
	if renderTopicMaxFeedRatio >= 0 {
		renderConfig.TopicMaxFeedRatio = renderTopicMaxFeedRatio
	}
	if renderTopicMinDiversityCount >= 0 {
		renderConfig.TopicMinDiversityCount = renderTopicMinDiversityCount
	}
	if renderTopicGrowthMargin > 0 {
		renderConfig.TopicGrowthMargin = renderTopicGrowthMargin
	}
}

func buildRenderConfig(cmd *cobra.Command, cfg *config.Config) *renderer.WorkflowConfig {
	// Start with config file values
	renderConfig := &renderer.WorkflowConfig{
		MaxAge:                 cfg.Render.DefaultMaxAge,
		MaxFeedAge:             cfg.Render.MaxFeedAge,
		Start:                  "",
		End:                    "",
		MinItemsPerFeed:        cfg.Render.DefaultMinItemsPerFeed,
		MaxItemsPerFeed:        cfg.Render.DefaultMaxItemsPerFeed,
		FeedsPerPage:           cfg.Render.FeedsPerPage,
		Sort:                   cfg.Render.Sort,
		SiteOverrides:          cfg.Render.Sites,
		ActivityFloorDays:      cfg.Render.ActivityFloorDays,
		ActivityCeilingDays:    cfg.Render.ActivityCeilingDays,
		TopicMaxFeedRatio:      cfg.Render.TopicMaxFeedRatio,
		TopicMinDiversityCount: cfg.Render.TopicMinDiversityCount,
		TopicGrowthMargin:      cfg.Topics.GrowthMargin,
		OutputDir:              cfg.Render.OutputDir,
		TemplatesDir:           cfg.Render.TemplatesDir,
		AssetsDir:              cfg.Render.AssetsDir,
		FeedsFile:              "",
		Format:                 cfg.FeedList.Format,
		Database:               cfg.Database,
		Clean:                  cfg.Render.DefaultClean,

		MigrationProgress: migrationReporter{},
	}

	// Override with command line flags if provided
	if renderMaxAge != "" {
		renderConfig.MaxAge = renderMaxAge
	}
	if cmd.Flags().Changed("max-feed-age") {
		renderConfig.MaxFeedAge = renderMaxFeedAge
	}
	if renderStart != "" {
		renderConfig.Start = renderStart
	}
	if renderEnd != "" {
		renderConfig.End = renderEnd
	}
	if renderMinItemsPerFeed >= 0 {
		renderConfig.MinItemsPerFeed = renderMinItemsPerFeed
	}
	if renderMaxItemsPerFeed >= 0 {
		renderConfig.MaxItemsPerFeed = renderMaxItemsPerFeed
	}
	if renderFeedsPerPage >= 0 {
		renderConfig.FeedsPerPage = renderFeedsPerPage
	}
	if renderFeedsSort != "" {
		renderConfig.Sort = renderFeedsSort
	}
	applyTopicRenderFlags(renderConfig)
	if cmd.Flags().Changed("output") {
		renderConfig.OutputDir = renderOutput
	}
	if renderTemplates != "" {
		renderConfig.TemplatesDir = renderTemplates
	}
	if renderAssets != "" {
		renderConfig.AssetsDir = renderAssets
	}
	if renderFeeds != "" {
		renderConfig.FeedsFile = renderFeeds
	}
	if cmd.Flags().Changed("format") {
		renderConfig.Format = renderFormat
	}
	if renderClean {
		renderConfig.Clean = renderClean
	}

	return renderConfig
}

func validateRenderConfig(renderConfig *renderer.WorkflowConfig) error {
	return validateRenderParams(renderConfig.MaxAge, renderConfig.Start, renderConfig.End,
		renderConfig.OutputDir, renderConfig.TemplatesDir, renderConfig.AssetsDir,
		renderConfig.FeedsFile, renderConfig.Format)
}

func validateRenderParams(maxAge, start, end, outputDir, templatesDir, assetsDir, feedsFile, format string) error {
	// Validate time parameters
	if maxAge != "" && (start != "" || end != "") {
		return fmt.Errorf("cannot specify both --max-age and explicit time range (--start/--end)")
	}

	// Validate template directory exists if specified
	if templatesDir != "" {
		if _, err := os.Stat(templatesDir); os.IsNotExist(err) {
			return fmt.Errorf("templates directory does not exist: %s", templatesDir)
		}
	}

	// Validate assets directory exists if specified
	if assetsDir != "" {
		if _, err := os.Stat(assetsDir); os.IsNotExist(err) {
			return fmt.Errorf("assets directory does not exist: %s", assetsDir)
		}
	}

	// Validate feed list file exists if specified
	if feedsFile != "" {
		if _, err := os.Stat(feedsFile); os.IsNotExist(err) {
			return fmt.Errorf("feed list file does not exist: %s", feedsFile)
		}

		// Validate format
		if format != "opml" && format != "text" {
			return fmt.Errorf("unsupported format: %s (must be 'opml' or 'text')", format)
		}
	}

	// Check if we can write to output directory
	if outputDir != "" {
		parent := filepath.Dir(outputDir)
		if _, err := os.Stat(parent); os.IsNotExist(err) {
			return fmt.Errorf("parent directory for output does not exist: %s", parent)
		}
	}

	return nil
}
