// Package update finds newer lazyaz releases and replaces the running
// binary with one. It talks to GitHub Releases over plain HTTPS and
// needs nothing but the standard library.
package update

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// repoPath is the release repository, as it appears in GitHub URLs.
const repoPath = "/karlssonsimon/lazyaz"

// Source is where releases are fetched from. BaseURL is the scheme and
// host only, so tests can point it at a local server.
type Source struct {
	BaseURL string
}

// GitHub is the public release source.
var GitHub = Source{BaseURL: "https://github.com"}

// noRedirectClient returns the first response as-is. Latest reads the
// tag out of the redirect itself and never needs the page behind it.
var noRedirectClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Latest returns the tag of the newest published release, e.g. "v0.36.0".
//
// It reads the tag from the redirect that <repo>/releases/latest issues
// instead of asking api.github.com: the API allows 60 unauthenticated
// requests per hour per IP, which a shared office address exhausts.
func (s Source) Latest(ctx context.Context) (string, error) {
	url := s.BaseURL + repoPath + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 300 || resp.StatusCode > 399 {
		return "", fmt.Errorf("latest release lookup: unexpected status %s", resp.Status)
	}
	const marker = "/releases/tag/"
	location := resp.Header.Get("Location")
	i := strings.LastIndex(location, marker)
	if i < 0 {
		return "", fmt.Errorf("latest release lookup: redirect %q names no release", location)
	}
	tag := location[i+len(marker):]
	// The tag ends up in download URLs, so only a plain version passes.
	if !Valid(tag) {
		return "", fmt.Errorf("latest release lookup: %q is not a version", tag)
	}
	return tag, nil
}

// Valid reports whether version is MAJOR.MINOR.PATCH with an optional
// leading "v". Development and snapshot builds ("dev", "0.36.0-next")
// are not valid: they have no place in the release order.
func Valid(version string) bool {
	_, ok := parse(version)
	return ok
}

// Newer reports whether latest is a later release than current. Either
// side failing to parse yields false, so an unknown build is never told
// to update.
func Newer(current, latest string) bool {
	cur, ok := parse(current)
	if !ok {
		return false
	}
	lat, ok := parse(latest)
	if !ok {
		return false
	}
	for i := range cur {
		if lat[i] != cur[i] {
			return lat[i] > cur[i]
		}
	}
	return false
}

func parse(version string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != len(out) {
		return out, false
	}
	for i, part := range parts {
		// Digits only, and short enough that Atoi cannot overflow.
		if part == "" || len(part) > 9 {
			return out, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return out, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
