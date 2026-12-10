package renderer

import (
	"bytes"
	"embed"
	"encoding/base64"
	"html/template"
	"io/fs"
	"regexp"
	"strings"
)

//go:embed templates
var embeddedTemplates embed.FS

//go:embed assets
var embeddedAssets embed.FS

// GetEmbeddedTemplates returns the embedded templates filesystem.
// This function panics if the embedded templates cannot be accessed,
// as this indicates a build-time error with embedded resources.
func GetEmbeddedTemplates() fs.FS {
	templatesFS, err := fs.Sub(embeddedTemplates, "templates")
	if err != nil {
		panic("failed to get embedded templates subdirectory: " + err.Error())
	}
	return templatesFS
}

// GetEmbeddedAssets returns the embedded assets filesystem.
// This function panics if the embedded assets cannot be accessed,
// as this indicates a build-time error with embedded resources.
func GetEmbeddedAssets() fs.FS {
	assetsFS, err := fs.Sub(embeddedAssets, "assets")
	if err != nil {
		panic("failed to get embedded assets subdirectory: " + err.Error())
	}
	return assetsFS
}

// pluralize returns singular when n is exactly 1, and plural otherwise.
func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// youtubeIDPattern matches the common YouTube URL shapes and captures the
// 11-character video id: watch?v=, youtu.be/, /embed/, /shorts/, /live/.
var youtubeIDPattern = regexp.MustCompile(
	`(?:youtube\.com/(?:watch\?(?:[^#]*&)?v=|embed/|shorts/|live/)|youtu\.be/)([A-Za-z0-9_-]{11})`,
)

// youtubeID extracts the video id from a YouTube URL, or "" if none. It lets a
// template embed a player without needing regex support of its own.
func youtubeID(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	m := youtubeIDPattern.FindStringSubmatch(rawURL)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// LoadTemplateFromFS loads and parses a template from the given filesystem.
func LoadTemplateFromFS(fsys fs.FS, name string) (*template.Template, error) {
	// Load the iframe template first (for use in the function)
	iframeTemplateContent, err := fs.ReadFile(fsys, "iframe_content.html")
	if err != nil {
		// Fall back to embedded if custom doesn't exist
		iframeTemplateContent, err = fs.ReadFile(GetEmbeddedTemplates(), "iframe_content.html")
		if err != nil {
			return nil, err
		}
	}

	iframeTmpl, err := template.New("iframe").Parse(string(iframeTemplateContent))
	if err != nil {
		return nil, err
	}

	tmpl := template.New(name).Funcs(template.FuncMap{
		"sparkline":       sparklineSVG,
		"trendDelta":      trendDelta,
		"trendDeltaClass": trendDeltaClass,
		"youtubeID":       youtubeID,
		"html": func(s string) template.HTML {
			// #nosec G203 - Intentional HTML output for template rendering
			return template.HTML(s)
		},
		"stripHTML": func(s string) string {
			// Remove HTML tags and clean up text for excerpts
			re := regexp.MustCompile(`<[^>]*>`)
			text := re.ReplaceAllString(s, "")
			// Clean up extra whitespace and normalize
			text = strings.TrimSpace(text)
			text = regexp.MustCompile(`\s+`).ReplaceAllString(text, " ")
			return text
		},
		"iframeContent": func(content string) template.URL {
			// Render the content through the iframe template
			var buf bytes.Buffer
			// #nosec G203 - Intentional HTML output for iframe content rendering
			if err := iframeTmpl.Execute(&buf, template.HTML(content)); err != nil {
				// Fallback to simple encoding if template fails
				encoded := base64.StdEncoding.EncodeToString([]byte(content))
				// #nosec G203 - Intentional URL output for iframe src
				return template.URL("data:text/html;charset=utf-8;base64," + encoded)
			}

			// Base64 encode the rendered template
			encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
			// Return as a data URL that can be used in iframe src
			// #nosec G203 - Intentional URL output for iframe src
			return template.URL("data:text/html;charset=utf-8;base64," + encoded)
		},
		// Template helper functions for pagination
		"sequence": func(start, end int) []int {
			result := make([]int, end-start+1)
			for i := range result {
				result[i] = start + i
			}
			return result
		},
		"add": func(a, b int) int {
			return a + b
		},
		"sub": func(a, b int) int {
			return a - b
		},
		"mul": func(a, b int) int {
			return a * b
		},
		"min": func(a, b int) int {
			if a < b {
				return a
			}
			return b
		},
		"pluralize": pluralize,
		// Helper for feed range display in pagination
		"feedRange": func(pageNum, feedsPerPage, totalFeeds int) map[string]int {
			start := (pageNum-1)*feedsPerPage + 1
			end := pageNum * feedsPerPage
			if end > totalFeeds {
				end = totalFeeds
			}
			return map[string]int{
				"Start": start,
				"End":   end,
			}
		},
	})

	content, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}

	return tmpl.Parse(string(content))
}

// LoadDefaultTemplate loads the default index.html template from embedded files.
func LoadDefaultTemplate() (*template.Template, error) {
	return LoadTemplateFromFS(GetEmbeddedTemplates(), "index.html")
}

// LoadDefaultTemplateByName loads a specific template from embedded files.
func LoadDefaultTemplateByName(name string) (*template.Template, error) {
	return LoadTemplateFromFS(GetEmbeddedTemplates(), name)
}

// LoadCustomTemplate loads a template from a custom filesystem path.
func LoadCustomTemplate(templateDir, name string) (*template.Template, error) {
	fsys := fsFromDirImpl(templateDir)
	return LoadTemplateFromFS(fsys, name)
}
