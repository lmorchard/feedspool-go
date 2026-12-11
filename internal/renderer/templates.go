package renderer

import (
	"bytes"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io/fs"
	"regexp"
	"sort"
	"strings"

	"github.com/lmorchard/feedspool-go/internal/database"
)

// The all: prefix includes files Go's embed would otherwise skip, notably the
// "_"-prefixed partials (e.g. templates/_item_content.html) — embed ignores
// names beginning with "_" or "." unless they are named or all:-prefixed.
//
//go:embed all:templates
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

// templateFuncMap returns the helper functions every template shares,
// including the iframe-content encoder that closes over iframeTmpl.
func templateFuncMap(iframeTmpl *template.Template) template.FuncMap {
	return template.FuncMap{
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
		// itemPtr returns a pointer to the slice element, so a partial invoked
		// through dict (which boxes values as interface{}) still resolves
		// pointer-receiver methods such as database.Item.EffectiveDate.
		"itemPtr": func(items []database.Item, i int) *database.Item {
			if i < 0 || i >= len(items) {
				return nil
			}
			return &items[i]
		},
		// dict builds a map from alternating key/value arguments, so a named
		// partial can receive more than one value (e.g. an item plus the page
		// metadata map) without a dedicated struct per call site.
		"dict": func(kv ...interface{}) (map[string]interface{}, error) {
			if len(kv)%2 != 0 {
				return nil, fmt.Errorf("dict: odd number of arguments")
			}
			m := make(map[string]interface{}, len(kv)/2)
			for i := 0; i < len(kv); i += 2 {
				key, ok := kv[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict: key %v is not a string", kv[i])
				}
				m[key] = kv[i+1]
			}
			return m, nil
		},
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
	}
}

// LoadTemplateFromFS loads and parses a template from the given filesystem.
func LoadTemplateFromFS(fsys fs.FS, name string) (*template.Template, error) {
	iframeTmpl, err := loadIframeTemplate(fsys)
	if err != nil {
		return nil, err
	}

	tmpl := template.New(name).Funcs(templateFuncMap(iframeTmpl))

	content, err := readWithFallback(fsys, name)
	if err != nil {
		return nil, err
	}

	if _, err := tmpl.Parse(string(content)); err != nil {
		return nil, err
	}

	// Parse partial templates ("_*.html") into the same set so a template may
	// reference them with {{template "name" .}}, and a custom template
	// directory can override just one piece (e.g. _item_content.html).
	for _, n := range partialNames(fsys) {
		b, err := readWithFallback(fsys, n)
		if err != nil {
			return nil, err
		}
		if _, err := tmpl.Parse(string(b)); err != nil {
			return nil, err
		}
	}

	return tmpl, nil
}

// loadIframeTemplate parses iframe_content.html, preferring the given
// filesystem and falling back to the embedded copy.
func loadIframeTemplate(fsys fs.FS) (*template.Template, error) {
	content, err := readWithFallback(fsys, "iframe_content.html")
	if err != nil {
		return nil, err
	}
	return template.New("iframe").Parse(string(content))
}

// readWithFallback reads name from fsys, falling back to the embedded templates
// when the given filesystem lacks it. This lets a custom template directory
// override one file (or partial) without copying the rest.
func readWithFallback(fsys fs.FS, name string) ([]byte, error) {
	if b, err := fs.ReadFile(fsys, name); err == nil {
		return b, nil
	}
	return fs.ReadFile(GetEmbeddedTemplates(), name)
}

// partialNames returns the sorted names of every "_*.html" partial present in
// either fsys or the embedded templates, so a custom directory that overrides
// only some partials still resolves the rest.
func partialNames(fsys fs.FS) []string {
	names := map[string]bool{}
	collectPartialNames(fsys, names)
	collectPartialNames(GetEmbeddedTemplates(), names)

	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// collectPartialNames adds the name of every "_*.html" file directly under root
// to names. A filesystem that cannot be read contributes nothing.
func collectPartialNames(root fs.FS, names map[string]bool) {
	entries, err := fs.ReadDir(root, ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if strings.HasPrefix(n, "_") && strings.HasSuffix(n, ".html") {
			names[n] = true
		}
	}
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
