package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

const latestReleaseURL = "https://api.github.com/repos/zfleeman/ffmpeg4discord/releases/latest"

// version is filled in when a release is built, with -ldflags "-X main.version=v1.2.3".
var version = ""

// currentVersion returns this build's version, or "dev" when it was built from a checkout.
func currentVersion() string {
	if version != "" {
		return version
	}
	// `go install ...@v1.2.3` records the version here instead
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") && !strings.Contains(info.Main.Version, "-") {
		return info.Main.Version
	}
	return "dev"
}

// checkForUpdate looks for a newer release in the background and sends its version, e.g. "v1.3.0". It sends nothing
// when there isn't one or GitHub can't be reached, since the notice is optional.
func checkForUpdate(url, current string) <-chan string {
	found := make(chan string, 1) // room for one, so this never waits for someone to read it
	if current == "dev" {
		return found
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return
		}
		defer response.Body.Close()
		var release struct {
			TagName string `json:"tag_name"`
		}
		if err := json.NewDecoder(response.Body).Decode(&release); err != nil {
			return
		}
		if slices.Compare(versionNumbers(release.TagName), versionNumbers(current)) > 0 {
			found <- release.TagName
		}
	}()
	return found
}

// updateCommand returns the command that updates this copy of ff4d, or "" when it didn't come from Homebrew or winget.
func updateCommand() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	// Homebrew runs ff4d through a link in its bin folder, and winget sometimes uses one too
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return ""
	}
	return updateCommandFor(path)
}

// updateCommandFor works out how ff4d was installed from the folder it's in.
func updateCommandFor(path string) string {
	switch {
	case strings.Contains(path, "/Cellar/ff4d/"):
		// By itself, brew upgrade can use a day-old package list that doesn't have the new version yet
		return "brew update && brew upgrade ff4d"
	case strings.Contains(path, `\WinGet\Packages\zfleeman.ff4d_`):
		return "winget upgrade zfleeman.ff4d"
	default:
		return ""
	}
}

// versionNumbers splits "v1.10.2" into [1 10 2], so that 1.10 counts as newer than 1.9.
func versionNumbers(version string) []int {
	var numbers []int
	for _, part := range strings.Split(strings.TrimPrefix(version, "v"), ".") {
		number, err := strconv.Atoi(part)
		if err != nil {
			break
		}
		numbers = append(numbers, number)
	}
	return numbers
}
