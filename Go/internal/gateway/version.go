package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Go releases are independent of the iOS and Android tags.
const Version = "0.3.0"

var ReleaseRepository = "GoldenglowMeow/GGGateway"

type githubRelease struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name  string `json:"name"`
		State string `json:"state"`
		Size  int64  `json:"size"`
	} `json:"assets"`
}

type releaseInfo struct {
	Latest    string `json:"latest"`
	URL       string `json:"url,omitempty"`
	CheckedAt int64  `json:"checkedAt"`
}

func releaseNumber(s string) ([3]int, bool) {
	var result [3]int
	fields := strings.Split(s, ".")
	if len(fields) != 3 {
		return result, false
	}
	for i, field := range fields {
		value, err := strconv.Atoi(field)
		if err != nil || value < 0 || strconv.Itoa(value) != field {
			return result, false
		}
		result[i] = value
	}
	return result, true
}

func releaseAsset(version, system, arch string) string {
	name := fmt.Sprintf("GGGateway-Linux-%s-v%s", arch, version)
	if system == "windows" {
		name = fmt.Sprintf("GGGateway-Windows-%s-v%s.exe", arch, version)
	}
	return name
}

func latestRelease(items []githubRelease, system, arch, installed string) (string, bool) {
	latest := installed
	found := false
	current, _ := releaseNumber(latest)
	for _, r := range items {
		v, tag := strings.CutPrefix(r.Tag, "go-v")
		if !tag || r.Draft || r.Prerelease {
			continue
		}
		num, ok := releaseNumber(v)
		if !ok || found && slices.Compare(num[:], current[:]) <= 0 {
			continue
		}
		expected := releaseAsset(v, system, arch)
		for _, asset := range r.Assets {
			if asset.Name == expected && asset.Size > 0 && asset.State == "uploaded" {
				found = true
				if slices.Compare(num[:], current[:]) > 0 {
					latest, current = v, num
				}
				break
			}
		}
	}
	return latest, found
}

type releaseChecker struct {
	mu        sync.Mutex
	transport http.RoundTripper
	checked   time.Time
	last      releaseInfo
	err       error
}

var repositoryPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$`)

func (c *releaseChecker) check(ctx context.Context, manual bool) (releaseInfo, error) {
	// Simultaneous tabs share one request. A manual retry bypasses the daily
	// cache, but double clicks cannot issue a burst of GitHub API calls.
	c.mu.Lock()
	defer c.mu.Unlock()
	ttl := 24 * time.Hour
	if c.err != nil {
		ttl = 15 * time.Minute
	}
	if manual {
		ttl = 5 * time.Second
	}
	if !c.checked.IsZero() && time.Since(c.checked) < ttl {
		return c.last, c.err
	}
	if err := ctx.Err(); err != nil {
		return releaseInfo{}, err
	}
	result, err := c.fetch(ctx)
	if ctx.Err() != nil {
		return releaseInfo{}, ctx.Err()
	}
	c.checked = time.Now()
	if err != nil {
		c.err = errors.New("无法检查更新，请稍后重试")
	} else {
		c.last, c.err = result, nil
	}
	return c.last, c.err
}

func (c *releaseChecker) fetch(ctx context.Context) (releaseInfo, error) {
	repo := ReleaseRepository
	if !repositoryPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return releaseInfo{}, errors.New("invalid release repository")
	}
	// Tags for all three platforms share the same feed. Stop at the first
	// page with a complete release for this target and keep a single timeout.
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client := &http.Client{Transport: c.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	const pages = 10
	var latest string
	for page := 1; page <= pages; page++ {
		items, err := fetchReleasePage(ctx, client, repo, page)
		if err != nil {
			return releaseInfo{}, err
		}
		var found bool
		latest, found = latestRelease(items, runtime.GOOS, runtime.GOARCH, Version)
		if found || len(items) < releasePageSize {
			break
		}
		if page == pages {
			return releaseInfo{}, errors.New("release page limit reached")
		}
	}
	result := releaseInfo{Latest: latest, CheckedAt: time.Now().UnixMilli()}
	if latest != Version {
		result.URL = "https://github.com/" + repo + "/releases/tag/go-v" + latest
	}
	return result, nil
}

const releasePageSize = 30

func fetchReleasePage(ctx context.Context, client *http.Client, repo string, page int) ([]githubRelease, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=%d&page=%d", repo, releasePageSize, page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "GGGateway/"+Version)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(res.Status)
	}
	var items []githubRelease
	if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&items); err != nil || items == nil {
		return nil, errors.New("invalid release response")
	}
	return items, nil
}
