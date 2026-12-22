package container

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	wt "github.com/patbaumgartner/watchtower/pkg/types"
)

// Tag-line resolution: containers pinned to a versioned tag follow newer patch
// releases of the same major.minor line (a "v1.113.5" pin tracks "v1.113.7"
// but never "v1.114.0"). The tag suffix must match exactly ("-slim" only ever
// tracks "-slim"), so variant images never switch lines and pre-releases are
// never picked up. Tags that do not parse as a version — latest, main, date
// stamps, digest pins — keep the historical behavior: pull the configured tag
// and compare image IDs.

// versionTagRegexp matches version-shaped tags: an optional "v" prefix, at
// least two dot-separated numeric components, and an optional "-suffix".
// Major-only tags ("3") are deliberately not matched: without a minor
// component there is no line to stay within.
var versionTagRegexp = regexp.MustCompile(`^v?(\d+(?:\.\d+)+)(-.*)?$`)

// versionTag is a parsed image tag: its numeric components plus the suffix
// that followed them ("" when the tag carried none).
type versionTag struct {
	parts  []int
	suffix string
}

func parseVersionTag(tag string) (versionTag, bool) {
	m := versionTagRegexp.FindStringSubmatch(tag)
	if m == nil {
		return versionTag{}, false
	}
	parts := make([]int, 0, 4)
	for _, component := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(component)
		if err != nil {
			return versionTag{}, false
		}
		parts = append(parts, n)
	}
	return versionTag{parts: parts, suffix: m[2]}, true
}

// sameLine reports whether two tags share a major.minor line.
func (v versionTag) sameLine(o versionTag) bool {
	return len(v.parts) >= 2 && len(o.parts) >= 2 &&
		v.parts[0] == o.parts[0] && v.parts[1] == o.parts[1]
}

// less reports whether v is numerically older than o; missing trailing
// components count as zero, so "1.2" is older than "1.2.1".
func (v versionTag) less(o versionTag) bool {
	for i := 0; i < len(v.parts) || i < len(o.parts); i++ {
		a, b := 0, 0
		if i < len(v.parts) {
			a = v.parts[i]
		}
		if i < len(o.parts) {
			b = o.parts[i]
		}
		if a != b {
			return a < b
		}
	}
	return false
}

// selectNewestTag returns the highest tag in registryTags that lies in the
// same major.minor line as currentTag, carries the identical suffix and is
// strictly newer. It returns "" when no candidate applies. The same version
// published under two spellings ("1.2.4" and "v1.2.4") resolves to the
// lexicographically greatest tag, so the choice is deterministic.
func selectNewestTag(currentTag string, registryTags []string) string {
	current, ok := parseVersionTag(currentTag)
	if !ok {
		return ""
	}

	var best versionTag
	bestTag := ""
	for _, candidate := range registryTags {
		parsed, ok := parseVersionTag(candidate)
		if !ok || !parsed.sameLine(current) || parsed.suffix != current.suffix {
			continue
		}
		if candidate == currentTag || !current.less(parsed) {
			continue
		}
		if bestTag == "" || best.less(parsed) || (!parsed.less(best) && candidate > bestTag) {
			best, bestTag = parsed, candidate
		}
	}
	return bestTag
}

// swapTag replaces the tag of an image reference while keeping the configured
// spelling (host, path and "v" prefix style) intact. It returns "" when the
// reference carries no tag separator.
func swapTag(imageName string, newTag string) string {
	colon := strings.LastIndex(imageName, ":")
	slash := strings.LastIndex(imageName, "/")
	if colon <= slash {
		return ""
	}
	return imageName[:colon+1] + newTag
}

// tagLister lists the registry tags for a container; it exists so the resolver
// can be exercised offline.
type tagLister func(container wt.Container, registryAuth string) ([]string, error)

// resolveUpdateTag returns the image reference watchtower should pull for the
// container instead of its configured tag: the newest patch release within the
// configured major.minor line. It returns "" when no resolution applies (the
// tag is not version-shaped, no newer tag exists, or the reference cannot be
// rebuilt), and an error only when the registry could not be reached; callers
// should fall back to the configured tag in that case.
func resolveUpdateTag(container wt.Container, registryAuth string, lister tagLister) (string, error) {
	imageName := container.ImageName()

	normalizedRef, err := reference.ParseDockerRef(imageName)
	if err != nil {
		return "", err
	}
	if _, tagged := normalizedRef.(reference.NamedTagged); !tagged {
		return "", nil // digest-pinned references are never resolvable
	}

	currentTag := normalizedRef.(reference.NamedTagged).Tag()
	if _, ok := parseVersionTag(currentTag); !ok {
		return "", nil
	}

	registryTags, err := lister(container, registryAuth)
	if err != nil {
		return "", fmt.Errorf("listing tags for %q: %w", imageName, err)
	}

	newest := selectNewestTag(currentTag, registryTags)
	if newest == "" || newest == currentTag {
		return "", nil
	}

	resolved := swapTag(imageName, newest)
	if resolved == "" || resolved == imageName {
		return "", nil
	}
	return resolved, nil
}
