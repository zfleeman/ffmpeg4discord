package version

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestUpdateAvailable(t *testing.T) {
	cases := []struct {
		current string
		latest  string
		want    bool
	}{
		{"0.1.9", "0.2.0", true},
		{"0.1.9", "0.1.9", false},
		{"0.4.9", "0.4.10", true},  // numeric comparison, not string comparison
		{"0.5.0", "0.4.1", false},  // newer local build
		{"dev", "0.4.1", true},     // unreadable version counts as oldest
		{"0.4.1", "", false},       // API unreachable
		{"", "0.4.1", false},       // unknown local version
		{"0.5.0rc1", "0.5.1", true},
	}
	for _, tc := range cases {
		got := Info{Current: tc.current, Latest: tc.latest}.UpdateAvailable()
		if got != tc.want {
			t.Fatalf("Info{%q, %q}.UpdateAvailable() = %v, want %v", tc.current, tc.latest, got, tc.want)
		}
	}
}

func TestCurrentVersionUsesLdflags(t *testing.T) {
	orig := Current
	t.Cleanup(func() { Current = orig })
	Current = "v1.2.3"
	if got := CurrentVersion(); got != "1.2.3" {
		t.Fatalf("CurrentVersion() = %q, want 1.2.3", got)
	}
	Current = ""
	if got := CurrentVersion(); got != "" {
		t.Fatalf("CurrentVersion() = %q, want empty in dev test build", got)
	}
}

func TestCheckWithClientSuccess(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("User-Agent") != "ffmpeg4discord" {
				t.Errorf("unexpected User-Agent: %q", r.Header.Get("User-Agent"))
			}
			return fakeResponse(
				http.StatusOK,
				`{"tag_name":"v1.2.3","html_url":"https://github.com/zfleeman/ffmpeg4discord/releases/tag/v1.2.3"}`,
			), nil
		}),
	}

	info := CheckWithClient(context.Background(), client, LatestReleaseAPI, "v1.0.0")
	if info.Current != "1.0.0" || info.Latest != "1.2.3" || !info.UpdateAvailable() {
		t.Fatalf("unexpected Info: %+v", info)
	}
	if info.ReleaseURL != "https://github.com/zfleeman/ffmpeg4discord/releases/tag/v1.2.3" {
		t.Fatalf("unexpected ReleaseURL: %q", info.ReleaseURL)
	}
}

func TestCheckWithClientHandlesFailuresGracefully(t *testing.T) {
	// Non-200 status (e.g. GitHub rate limit)
	client403 := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeResponse(http.StatusForbidden, "rate limited"), nil
		}),
	}
	if info := CheckWithClient(context.Background(), client403, LatestReleaseAPI, "1.0.0"); info.Latest != "" || info.UpdateAvailable() {
		t.Fatalf("expected no latest version on 403, got %+v", info)
	}

	// Bad JSON
	clientBad := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeResponse(http.StatusOK, "not json"), nil
		}),
	}
	if info := CheckWithClient(context.Background(), clientBad, LatestReleaseAPI, "1.0.0"); info.Latest != "" || info.UpdateAvailable() {
		t.Fatalf("expected no latest version on bad JSON, got %+v", info)
	}

	// Network failure
	clientErr := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("no network")
		}),
	}
	if info := CheckWithClient(context.Background(), clientErr, LatestReleaseAPI, "1.0.0"); info.Latest != "" || info.UpdateAvailable() {
		t.Fatalf("expected no latest version on network error, got %+v", info)
	}
}
