package version

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const (
	// LatestReleaseAPI is the GitHub API endpoint used to check for newer releases.
	LatestReleaseAPI = "https://api.github.com/repos/zfleeman/ffmpeg4discord/releases/latest"
	// ReleasesPageURL is the fallback URL shown when pointing users to downloads.
	ReleasesPageURL = "https://github.com/zfleeman/ffmpeg4discord/releases/latest"
	// CheckTimeout caps how long startup waits for GitHub before skipping the update notice.
	CheckTimeout = 1500 * time.Millisecond
)

// Current is injected at build time via -ldflags "-X .../internal/version.Current=...".
var Current = ""

// Info holds the running version and the newest GitHub release version, if reachable.
type Info struct {
	Current    string
	Latest     string
	ReleaseURL string
}

// UpdateAvailable reports whether Latest is a newer numeric version than Current.
func (i Info) UpdateAvailable() bool {
	if i.Current == "" || i.Latest == "" {
		return false
	}
	return compareVersionNumbers(versionNumbers(i.Latest), versionNumbers(i.Current)) > 0
}

// CurrentVersion returns the build-time version or Go module version when installed via go install.
func CurrentVersion() string {
	if Current != "" {
		return strings.TrimPrefix(Current, "v")
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return ""
}

// Check compares the running binary's version against the latest GitHub Release.
// Network errors, timeouts, and rate limits are ignored so startup is never blocked.
func Check(ctx context.Context) Info {
	client := &http.Client{Timeout: CheckTimeout}
	return CheckWithClient(ctx, client, LatestReleaseAPI, CurrentVersion())
}

// CheckWithClient is Check with injectable HTTP client, endpoint, and current version for tests.
func CheckWithClient(ctx context.Context, client *http.Client, apiURL, current string) Info {
	info := Info{
		Current:    strings.TrimPrefix(current, "v"),
		ReleaseURL: ReleasesPageURL,
	}

	reqCtx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return info
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ffmpeg4discord")

	resp, err := client.Do(req)
	if err != nil {
		return info
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return info
	}

	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return info
	}

	info.Latest = strings.TrimPrefix(strings.TrimSpace(payload.TagName), "v")
	if payload.HTMLURL != "" {
		info.ReleaseURL = payload.HTMLURL
	}
	return info
}

// versionNumbers extracts leading dot-separated integers (e.g. "0.4.1rc1" -> [0, 4, 1]).
func versionNumbers(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return nil
	}
	var nums []int
	for _, part := range strings.Split(v, ".") {
		end := 0
		for end < len(part) && part[end] >= '0' && part[end] <= '9' {
			end++
		}
		if end == 0 {
			break
		}
		n, err := strconv.Atoi(part[:end])
		if err != nil {
			break
		}
		nums = append(nums, n)
		// Stop after a segment that had a non-numeric suffix like "1rc1".
		if end < len(part) {
			break
		}
	}
	return nums
}

func compareVersionNumbers(a, b []int) int {
	maxLen := max(len(a), len(b))
	for i := 0; i < maxLen; i++ {
		var av, bv int
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			if av > bv {
				return 1
			}
			return -1
		}
	}
	return 0
}
