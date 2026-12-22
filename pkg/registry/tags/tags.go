// Package tags lists the tags a registry publishes for an image repository.
// Watchtower uses it to resolve versioned image pins to the newest patch
// release within the same major.minor line before pulling.
package tags

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/patbaumgartner/watchtower/internal/meta"
	"github.com/patbaumgartner/watchtower/pkg/registry/auth"
	"github.com/patbaumgartner/watchtower/pkg/registry/digest"
	"github.com/patbaumgartner/watchtower/pkg/registry/helpers"
	"github.com/patbaumgartner/watchtower/pkg/types"
	"github.com/sirupsen/logrus"
)

const (
	// tagsPageSize requests the largest page the registry APIs we support serve.
	tagsPageSize = 1000
	// maxPages bounds pagination so a runaway registry cannot stall a session.
	maxPages = 25
)

// tagsClient is shared so that registry connections are pooled across containers.
var tagsClient = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errors.New("registry tags list redirect must use HTTPS")
		}
		return nil
	},
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	},
}

// BuildTagsURL constructs the registry tags/list URL for the image repository
// the container was started from.
func BuildTagsURL(container types.Container) (string, error) {
	normalizedRef, err := reference.ParseDockerRef(container.ImageName())
	if err != nil {
		return "", err
	}
	if _, isTagged := normalizedRef.(reference.NamedTagged); !isTagged {
		return "", errors.New("Parsed container image ref has no tag: " + normalizedRef.String())
	}

	host, _ := helpers.GetRegistryAddress(normalizedRef.Name())
	img := reference.Path(normalizedRef)

	logrus.WithFields(logrus.Fields{
		"image":      img,
		"normalized": normalizedRef.Name(),
		"host":       host,
	}).Debug("Parsing image ref for tag listing")

	u := url.URL{
		Scheme:   "https",
		Host:     host,
		Path:     fmt.Sprintf("/v2/%s/tags/list", img),
		RawQuery: fmt.Sprintf("n=%d", tagsPageSize),
	}
	return u.String(), nil
}

// ListTags returns every tag the registry publishes for the container's image
// repository, following pagination up to maxPages.
func ListTags(container types.Container, registryAuth string) ([]string, error) {
	listURL, err := BuildTagsURL(container)
	if err != nil {
		return nil, err
	}

	registryAuth = digest.TransformAuth(registryAuth)
	token, err := auth.GetToken(container, registryAuth)
	if err != nil {
		return nil, err
	}

	var all []string
	for page := 0; page < maxPages; page++ {
		pageTags, next, err := fetchPage(listURL, token)
		if err != nil {
			return nil, err
		}
		all = append(all, pageTags...)
		if next == "" {
			return all, nil
		}
		listURL = next
	}
	logrus.WithField("pages", maxPages).Warn("Tag listing hit the pagination cap; the tag set may be incomplete")
	return all, nil
}

// fetchPage retrieves one tags/list page and returns its tags plus the URL of
// the next page ("" when the Link header advertises none).
func fetchPage(listURL string, token string) (pageTags []string, next string, err error) {
	req, err := http.NewRequest(http.MethodGet, listURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", meta.UserAgent)
	if token != "" {
		req.Header.Set("Authorization", token)
	}

	logrus.WithField("url", listURL).Debug("Listing registry tags")

	res, err := tagsClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		wwwAuthHeader := res.Header.Get("www-authenticate")
		if wwwAuthHeader == "" {
			wwwAuthHeader = "not present"
		}
		return nil, "", fmt.Errorf("registry responded to tags list request with %q, auth: %q", res.Status, wwwAuthHeader)
	}

	var body struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, "", err
	}
	return body.Tags, nextPageURL(res.Header.Get("Link"), listURL), nil
}

// nextPageURL extracts the next page's URL from a Link header. Registries
// advertise it either as a relative path with a "last" cursor (GHCR) or as an
// absolute HTTPS URI (Docker Hub); anything else — plain-HTTP URIs, missing
// cursors, headers without a next entry — yields "" (pagination stops).
func nextPageURL(link string, currentURL string) string {
	for _, entry := range strings.Split(link, ",") {
		if !strings.Contains(entry, `rel="next"`) {
			continue
		}
		open := strings.Index(entry, "<")
		closing := strings.Index(entry, ">")
		if open < 0 || closing <= open {
			continue
		}
		uri := entry[open+1 : closing]
		if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") {
			parsed, err := url.Parse(uri)
			if err != nil || parsed.Scheme != "https" {
				return ""
			}
			return uri
		}
		if !strings.HasPrefix(uri, "/") {
			return ""
		}
		base, err := url.Parse(currentURL)
		if err != nil {
			return ""
		}
		return base.Scheme + "://" + base.Host + uri
	}
	return ""
}
