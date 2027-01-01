package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckForUpdate(t *testing.T) {
	tests := []struct {
		name, latest, current string
		want                  string // "" for no notice
	}{
		{"newer", "v1.2.0", "v1.1.9", "v1.2.0"},
		{"compares numbers, not text", "v1.10.0", "v1.9.0", "v1.10.0"},
		{"extra part", "v1.2.1", "v1.2", "v1.2.1"},
		{"same", "v1.2.0", "v1.2.0", ""},
		{"older", "v0.5.1", "v1.0.0", ""},
		{"not a version", "nightly", "v1.0.0", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// answered is closed once GitHub's stand-in has replied, so "no notice" isn't just "too early to tell"
			answered := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"tag_name": %q}`, test.latest)
				close(answered)
			}))
			defer server.Close()

			found := checkForUpdate(server.URL, test.current)
			select {
			case <-answered:
			case <-time.After(10 * time.Second):
				t.Fatal("the update check never asked for the latest release")
			}
			select {
			case got := <-found:
				if got != test.want {
					t.Errorf("got %q, want %q", got, test.want)
				}
			case <-time.After(200 * time.Millisecond):
				if test.want != "" {
					t.Errorf("got no notice, want %q", test.want)
				}
			}
		})
	}
}

func TestUpdateCommand(t *testing.T) {
	tests := []struct{ name, path, want string }{
		{"Homebrew on a Mac", "/opt/homebrew/Cellar/ff4d/1.1.0/bin/ff4d", "brew update && brew upgrade ff4d"},
		{"Homebrew on Linux", "/home/linuxbrew/.linuxbrew/Cellar/ff4d/1.1.0/bin/ff4d", "brew update && brew upgrade ff4d"},
		{"winget", `C:\Users\me\AppData\Local\Microsoft\WinGet\Packages\zfleeman.ff4d_Microsoft.Winget.Source_8wekyb3d8bbwe\ff4d.exe`,
			"winget upgrade zfleeman.ff4d"},
		{"winget for every user", `C:\Program Files\WinGet\Packages\zfleeman.ff4d_Microsoft.Winget.Source_8wekyb3d8bbwe\ff4d.exe`,
			"winget upgrade zfleeman.ff4d"},
		{"install script", `C:\Users\me\AppData\Local\Programs\ff4d\ff4d.exe`, ""},
		{"go install", "/home/me/go/bin/ff4d", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := updateCommandFor(test.path); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestDevelopmentBuildsSkipTheUpdateCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("asked GitHub for the latest release")
	}))
	defer server.Close()
	checkForUpdate(server.URL, "dev")
	time.Sleep(50 * time.Millisecond)
}
