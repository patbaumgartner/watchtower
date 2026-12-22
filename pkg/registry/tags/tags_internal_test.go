package tags

import "testing"

func TestNextPageURL(t *testing.T) {
	cases := []struct {
		name       string
		link       string
		currentURL string
		expected   string
	}{
		{
			name:       "relative path with cursor",
			link:       `</v2/immich-app/immich-server/tags/list?last=commit-283067e&n=1000>; rel="next"`,
			currentURL: "https://ghcr.io/v2/immich-app/immich-server/tags/list?n=1000",
			expected:   "https://ghcr.io/v2/immich-app/immich-server/tags/list?last=commit-283067e&n=1000",
		},
		{
			name:       "picks the next entry when prev is listed first",
			link:       `</v2/x/y/tags/list?last=aaa&n=100>; rel="prev", </v2/x/y/tags/list?last=bbb&n=100>; rel="next"`,
			currentURL: "https://registry.example/v2/x/y/tags/list?n=100",
			expected:   "https://registry.example/v2/x/y/tags/list?last=bbb&n=100",
		},
		{
			name:       "no link header",
			link:       ``,
			currentURL: "https://registry.example/v2/x/y/tags/list",
			expected:   "",
		},
		{
			name:       "prev-only link header",
			link:       `</v2/x/y/tags/list?last=aaa&n=100>; rel="prev"`,
			currentURL: "https://registry.example/v2/x/y/tags/list",
			expected:   "",
		},
		{
			name:       "absolute HTTPS URI is followed",
			link:       `<https://index.docker.io/v2/x/y/tags/list?last=bbb&n=100>; rel="next"`,
			currentURL: "https://registry.example/v2/x/y/tags/list?n=100",
			expected:   "https://index.docker.io/v2/x/y/tags/list?last=bbb&n=100",
		},
		{
			name:       "absolute plain-HTTP URI is refused",
			link:       `<http://index.docker.io/v2/x/y/tags/list?last=bbb>; rel="next"`,
			currentURL: "https://registry.example/v2/x/y/tags/list",
			expected:   "",
		},
		{
			name:       "malformed link entry",
			link:       `rel="next"`,
			currentURL: "https://registry.example/v2/x/y/tags/list",
			expected:   "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := nextPageURL(c.link, c.currentURL); got != c.expected {
				t.Errorf("nextPageURL(%q, %q) = %q, want %q", c.link, c.currentURL, got, c.expected)
			}
		})
	}
}
