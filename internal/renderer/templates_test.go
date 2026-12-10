package renderer

import "testing"

const (
	testPluralizeSingular = "feed"
	testPluralizePlural   = "feeds"
)

func TestPluralize(t *testing.T) {
	tests := []struct {
		name     string
		n        int
		singular string
		plural   string
		want     string
	}{
		{
			name: "zero is plural", n: 0,
			singular: testPluralizeSingular, plural: testPluralizePlural, want: testPluralizePlural,
		},
		{
			name: "one is singular", n: 1,
			singular: testPluralizeSingular, plural: testPluralizePlural, want: testPluralizeSingular,
		},
		{
			name: "two is plural", n: 2,
			singular: testPluralizeSingular, plural: testPluralizePlural, want: testPluralizePlural,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pluralize(tt.n, tt.singular, tt.plural); got != tt.want {
				t.Errorf("pluralize(%d, %q, %q) = %q, want %q", tt.n, tt.singular, tt.plural, got, tt.want)
			}
		})
	}
}

func TestYoutubeID(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{"watch", "https://www.youtube.com/watch?v=" + testVideoID, testVideoID},
		{"watch with params", "https://www.youtube.com/watch?app=desktop&v=" + testVideoID + "&t=30s", testVideoID},
		{"short link", "https://youtu.be/" + testVideoID, testVideoID},
		{"embed", "https://www.youtube.com/embed/" + testVideoID, testVideoID},
		{"shorts", "https://www.youtube.com/shorts/" + testVideoID, testVideoID},
		{"live", "https://www.youtube.com/live/" + testVideoID, testVideoID},
		{"not youtube", "https://example.com/watch?v=" + testVideoID, ""},
		{"channel page", "https://www.youtube.com/@adriansdigitalbasement", ""},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := youtubeID(tt.url); got != tt.want {
				t.Errorf("youtubeID(%q) = %q, want %q", tt.url, got, tt.want)
			}
		})
	}
}
