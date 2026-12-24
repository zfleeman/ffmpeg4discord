package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// baselineCase is one entry in testdata/baseline: a made-up video, the settings to encode it with, and what the
// last Python version of ff4d (v0.5.0) did with them. One thing changed since then: "-map 0:v" is now "-map 0:v:0",
// which leaves out cover art. A case has either Commands or an Error, never both.
type baselineCase struct {
	Video         string          `json:"video"`         // a key in videos.json
	File          string          `json:"file"`          // the video's file name
	FFmpeg        string          `json:"ffmpeg"`        // ffmpeg's version
	Configuration string          `json:"configuration"` // the options ffmpeg was built with
	Settings      json.RawMessage `json:"settings"`
	Commands      [][]string      `json:"commands"`
	Error         string          `json:"error"`
}

// readBaseline decodes one file from testdata/baseline into v. An unknown field is an error, so a typo can't hide.
func readBaseline(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "baseline", name))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// loadBaseline returns ffprobe's output for each made-up video, and every case under a name like "codecs/x264".
func loadBaseline(t *testing.T) (videos map[string]json.RawMessage, cases map[string]baselineCase) {
	t.Helper()
	readBaseline(t, "videos.json", &videos)

	files, err := filepath.Glob(filepath.Join("testdata", "baseline", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	cases = map[string]baselineCase{}
	for _, file := range files {
		name := filepath.Base(file)
		if name == "videos.json" {
			continue
		}
		var topic map[string]baselineCase
		readBaseline(t, name, &topic)
		for caseName, c := range topic {
			cases[strings.TrimSuffix(name, ".json")+"/"+caseName] = c
		}
	}
	return videos, cases
}

func TestBaselineIsComplete(t *testing.T) {
	videos, cases := loadBaseline(t)
	if len(cases) == 0 {
		t.Fatal("no baseline cases found")
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := videos[c.Video]; !ok {
				t.Errorf("video %q isn't in videos.json", c.Video)
			}
			if len(c.Settings) == 0 {
				t.Error("no settings")
			}
			if (len(c.Commands) > 0) == (c.Error != "") {
				t.Errorf("want commands or an error, got %d commands and error %q", len(c.Commands), c.Error)
			}
		})
	}
}
