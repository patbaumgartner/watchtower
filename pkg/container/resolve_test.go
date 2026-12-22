package container

import (
	"errors"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	dockercontainer "github.com/moby/moby/api/types/container"
	wt "github.com/patbaumgartner/watchtower/pkg/types"
)

func newTestContainer(imageRef string) *Container {
	return NewContainer(&dockercontainer.InspectResponse{
		ID:   "test-container-id",
		Name: "/test-container",
		Config: &dockercontainer.Config{
			Image:  imageRef,
			Labels: map[string]string{},
		},
	}, nil)
}

func TestParseVersionTag(t *testing.T) {
	cases := []struct {
		tag    string
		ok     bool
		parts  []int
		suffix string
	}{
		{"v1.113.5", true, []int{1, 113, 5}, ""},
		{"1.113.5", true, []int{1, 113, 5}, ""},
		{"3.1", true, []int{3, 1}, ""},
		{"2.5.13-slim", true, []int{2, 5, 13}, "-slim"},
		{"2.5.13-slim-rootless", true, []int{2, 5, 13}, "-slim-rootless"},
		{"3.4.0.0", true, []int{3, 4, 0, 0}, ""},
		{"v11.6", true, []int{11, 6}, ""},
		{"2024.10.22-7ca5933", true, []int{2024, 10, 22}, "-7ca5933"},
		// Not version-shaped:
		{"latest", false, nil, ""},
		{"main", false, nil, ""},
		{"3", false, nil, ""}, // major-only: no minor line to stay within
		{"v3", false, nil, ""},
		{"1.2.x", false, nil, ""},
		{"", false, nil, ""},
		{"v", false, nil, ""},
	}
	for _, c := range cases {
		got, ok := parseVersionTag(c.tag)
		if ok != c.ok {
			t.Errorf("parseVersionTag(%q) ok = %v, want %v", c.tag, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if len(got.parts) != len(c.parts) {
			t.Errorf("parseVersionTag(%q) parts = %v, want %v", c.tag, got.parts, c.parts)
			continue
		}
		for i := range got.parts {
			if got.parts[i] != c.parts[i] {
				t.Errorf("parseVersionTag(%q) parts = %v, want %v", c.tag, got.parts, c.parts)
				break
			}
		}
		if got.suffix != c.suffix {
			t.Errorf("parseVersionTag(%q) suffix = %q, want %q", c.tag, got.suffix, c.suffix)
		}
	}
}

func TestSelectNewestTag(t *testing.T) {
	cases := []struct {
		name     string
		current  string
		tags     []string
		expected string
	}{
		{"patch line floats", "v1.113.5", []string{"v1.113.5", "v1.113.6", "v1.113.7", "v1.114.2", "latest"}, "v1.113.7"},
		{"alias minor tag resolves", "3.1", []string{"3.1", "3.1.1", "3.2.0"}, "3.1.1"},
		{"suffix must match exactly", "2.5.12-slim", []string{"2.5.12-slim", "2.5.13-slim", "2.5.13-slim-rootless", "2.5.13"}, "2.5.13-slim"},
		{"variant suffix blocks update", "v11.6", []string{"v11.6", "v11.6.4-alpine", "v11.7"}, ""},
		{"zero major alias is not newer", "v0.46", []string{"v0.46", "v0.46.0", "v0.47.0"}, ""},
		{"zero major patch floats", "v0.46.0", []string{"v0.46.0", "v0.46.1", "v0.47.0"}, "v0.46.1"},
		{"minor and major lines never crossed", "v1.113.5", []string{"v2.0.0", "v1.114.0"}, ""},
		{"four component tags", "3.4.0.0", []string{"3.4.0.0", "3.4.0.1", "4.3.0-full"}, "3.4.0.1"},
		{"numeric not lexicographic", "1.2.3", []string{"1.2.9", "1.2.10"}, "1.2.10"},
		{"pre-releases excluded by suffix", "1.2.3", []string{"1.2.4-rc1", "1.2.4"}, "1.2.4"},
		{"tie resolves lexicographically", "v1.2.3", []string{"1.2.4", "v1.2.4"}, "v1.2.4"},
		{"non-version pin falls back", "latest", []string{"1.0.0", "2.0.0"}, ""},
		{"major-only pin falls back", "3", []string{"3.1", "3.9"}, ""},
		{"no candidates", "v1.0.0", []string{"v1.0.0"}, ""},
		{"older tags ignored", "v1.2.9", []string{"v1.2.3", "v1.2.8"}, ""},
		{"empty tag list", "v1.2.3", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := selectNewestTag(c.current, c.tags); got != c.expected {
				t.Errorf("selectNewestTag(%q, %v) = %q, want %q", c.current, c.tags, got, c.expected)
			}
		})
	}
}

func TestSwapTag(t *testing.T) {
	cases := []struct {
		imageName string
		newTag    string
		expected  string
	}{
		{"litellm/litellm:v1.113.5", "v1.113.7", "litellm/litellm:v1.113.7"},
		{"registry.local:5000/tools/app:1.2.3", "1.2.4", "registry.local:5000/tools/app:1.2.4"},
		{"nginx:latest", "1.0.0", "nginx:1.0.0"},
		{"nginx", "1.0.0", ""}, // no tag separator
	}
	for _, c := range cases {
		if got := swapTag(c.imageName, c.newTag); got != c.expected {
			t.Errorf("swapTag(%q, %q) = %q, want %q", c.imageName, c.newTag, got, c.expected)
		}
	}
}

func TestResolveUpdateTag(t *testing.T) {
	listerFor := func(tags []string, err error) tagLister {
		return func(_ wt.Container, _ string) ([]string, error) {
			return tags, err
		}
	}

	t.Run("resolves within line keeping the configured spelling", func(t *testing.T) {
		c := newTestContainer("litellm/litellm:v1.113.5")
		got, err := resolveUpdateTag(c, "", listerFor([]string{"v1.113.5", "v1.113.6", "v1.113.7", "v1.114.0"}, nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "litellm/litellm:v1.113.7" {
			t.Errorf("resolveUpdateTag = %q, want %q", got, "litellm/litellm:v1.113.7")
		}
	})

	t.Run("registry host and port preserved", func(t *testing.T) {
		c := newTestContainer("registry.local:5000/tools/app:1.2.3")
		got, err := resolveUpdateTag(c, "", listerFor([]string{"1.2.3", "1.2.4", "2.0.0"}, nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "registry.local:5000/tools/app:1.2.4" {
			t.Errorf("resolveUpdateTag = %q, want %q", got, "registry.local:5000/tools/app:1.2.4")
		}
	})

	t.Run("non-version pin falls back", func(t *testing.T) {
		c := newTestContainer("gotify/server:latest")
		got, err := resolveUpdateTag(c, "", listerFor([]string{"latest", "3.1.1"}, nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "" {
			t.Errorf("resolveUpdateTag = %q, want empty", got)
		}
	})

	t.Run("digest-pinned reference falls back", func(t *testing.T) {
		c := newTestContainer("registry.local/tools/app@sha256:0000000000000000000000000000000000000000000000000000000000000000")
		got, err := resolveUpdateTag(c, "", listerFor([]string{"1.2.3"}, nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "" {
			t.Errorf("resolveUpdateTag = %q, want empty", got)
		}
	})

	t.Run("lister errors propagate", func(t *testing.T) {
		c := newTestContainer("litellm/litellm:v1.113.5")
		got, err := resolveUpdateTag(c, "", listerFor(nil, errors.New("registry unreachable")))
		if err == nil {
			t.Fatal("expected an error, got none")
		}
		if got != "" {
			t.Errorf("resolveUpdateTag = %q, want empty", got)
		}
	})
}

func TestImageNameResolvedOverride(t *testing.T) {
	c := newTestContainer("litellm/litellm:v1.113.5")
	if got := c.ImageName(); got != "litellm/litellm:v1.113.5" {
		t.Errorf("ImageName() = %q, want %q", got, "litellm/litellm:v1.113.5")
	}
	c.resolvedImage = "litellm/litellm:v1.113.7"
	if got := c.ImageName(); got != "litellm/litellm:v1.113.7" {
		t.Errorf("ImageName() with resolvedImage = %q, want %q", got, "litellm/litellm:v1.113.7")
	}
}

func TestResolvedTagNotPulled(t *testing.T) {
	c := newTestContainer("litellm/litellm:v1.113.5")

	if resolvedTagNotPulled(c, nil) {
		t.Error("nil error must not count as not-pulled")
	}
	if resolvedTagNotPulled(c, errors.New("permission denied")) {
		t.Error("non-notfound errors must propagate")
	}
	if resolvedTagNotPulled(c, cerrdefs.ErrNotFound) {
		t.Error("missing tag without resolution must stay an error")
	}

	c.resolvedImage = "litellm/litellm:v1.113.7"
	if !resolvedTagNotPulled(c, cerrdefs.ErrNotFound) {
		t.Error("missing resolved tag must mean 'no update' (pull was skipped on digest match)")
	}
	if resolvedTagNotPulled(c, errors.New("daemon down")) {
		t.Error("daemon errors must propagate even with a resolved tag")
	}
}
