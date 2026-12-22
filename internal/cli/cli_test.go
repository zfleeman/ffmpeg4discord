package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testOptions(t *testing.T) (ParseOptions, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	return ParseOptions{
		GOOS: "linux",
		UserConfigDir: func() (string, error) {
			return t.TempDir(), nil
		},
		IsPortInUse: func(int) bool { return false },
		RandPort:    func() int { return 5432 },
		Stderr:      &bytes.Buffer{},
		Logger:      log.New(&logs, "", 0),
	}, &logs
}

func writeConfigFile(t *testing.T, dir, name string, data map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestParseRequiresFilename(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := ParseWithOptions([]string{"--no-config"}, opts)
	if err == nil || !strings.Contains(err.Error(), "missing input filename") {
		t.Fatalf("expected missing filename error, got %v", err)
	}
}

func TestParseHintWhenFlagsFollowFilename(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := ParseWithOptions([]string{"clip.mp4", "-s", "10"}, opts)
	if err == nil || !strings.Contains(err.Error(), "flags must come before the filename") {
		t.Fatalf("expected flag-order hint, got %v", err)
	}
}

func TestParseRejectsExtraPositionals(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := ParseWithOptions([]string{"a.mp4", "b.mp4"}, opts)
	if err == nil || !strings.Contains(err.Error(), "expected 1 input filename") {
		t.Fatalf("expected extra positional error, got %v", err)
	}
}

func TestParseHelpReturnsErrHelp(t *testing.T) {
	opts, _ := testOptions(t)
	var stderr bytes.Buffer
	opts.Stderr = &stderr
	_, err := ParseWithOptions([]string{"--help"}, opts)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	if !strings.Contains(stderr.String(), "Usage: ff4d [flags] <filename>") {
		t.Fatalf("expected usage header in stderr, got:\n%s", stderr.String())
	}
}

func TestParseDefaults(t *testing.T) {
	opts, _ := testOptions(t)
	args, err := ParseWithOptions([]string{"--no-config", "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Args{
		Filename:       "file.mp4",
		TargetFilesize: 20,
		AudioBitrate:   96,
		Codec:          "x264",
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got %+v, want %+v", args, want)
	}
}

func TestParseOptionalFlags(t *testing.T) {
	opts, _ := testOptions(t)
	argv := []string{
		"-o", "outdir",
		"--filename-times",
		"--approx",
		"--dry-run",
		"--from", "00:01:00",
		"--to", "00:02:00",
		"-s", "15.5",
		"-a", "128",
		"-c", "vp9",
		"-v",
		"-x", "10x10x100x100",
		"-r", "1280x720",
		"-f", "30",
		"-an",
		"--amix-normalize",
		"--astreams", "0, 2,2",
		"--web",
		"-p", "5050",
		"--no-config",
		"file.mp4",
	}
	args, err := ParseWithOptions(argv, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Args{
		Filename:        "file.mp4",
		Output:          "outdir",
		FilenameTimes:   true,
		Approx:          true,
		DryRun:          true,
		Start:           "00:01:00",
		End:             "00:02:00",
		TargetFilesize:  15.5,
		AudioBitrate:    128,
		Codec:           "vp9",
		Verbose:         true,
		Crop:            "10x10x100x100",
		Resolution:      "1280x720",
		Framerate:       30,
		NoAudio:         true,
		Amix:            true, // implied by --amix-normalize
		AmixNormalize:   true,
		AudioStreams:    []int{0, 2},
		AudioStreamsSet: true,
		Web:             true,
		Port:            5050,
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got  %+v\nwant %+v", args, want)
	}
}

func TestParseRejectsUnknownCodecAndPlatformMismatch(t *testing.T) {
	opts, _ := testOptions(t)
	opts.GOOS = "linux"

	for _, codec := range []string{"invalid_codec", "h264_videotoolbox", "h264_amf"} {
		_, err := ParseWithOptions([]string{"--no-config", "-c", codec, "file.mp4"}, opts)
		if err == nil || !strings.Contains(err.Error(), "invalid codec") {
			t.Fatalf("codec %q: expected invalid codec error, got %v", codec, err)
		}
	}
}

func TestParseRejectsConfigAndNoConfigTogether(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := ParseWithOptions([]string{"--config", "a.json", "--no-config", "file.mp4"}, opts)
	if err == nil || !strings.Contains(err.Error(), "cannot be used together") {
		t.Fatalf("expected mutual exclusion error, got %v", err)
	}
}

func TestConfigMergesAndCLIWins(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()
	cfgPath := writeConfigFile(t, dir, "config.json", map[string]any{
		"output":          "mydir",
		"target_filesize": 10,
		"audio_br":        128,
		"codec":           "vp9",
		"approx":          true,
		"filename_times":  true,
		"from":            "00:00:10",
		"resolution":      720,
		"framerate":       60,
		"astreams":        []any{"0", 2, "2"},
		"port":            5050,
	})

	// Explicitly setting -s 20 (the built-in default) and --approx=false must beat the config file.
	args, err := ParseWithOptions([]string{
		"--config", cfgPath,
		"-s", "20",
		"--approx=false",
		"-c", "x264",
		"file.mp4",
	}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.TargetFilesize != 20 {
		t.Fatalf("TargetFilesize = %v, want 20", args.TargetFilesize)
	}
	if args.Approx {
		t.Fatalf("Approx = true, want false")
	}
	if args.Codec != "x264" {
		t.Fatalf("Codec = %q, want x264", args.Codec)
	}
	if args.Output != "mydir" || args.AudioBitrate != 128 || args.Resolution != "720" || args.Framerate != 60 {
		t.Fatalf("config fields not applied: %+v", args)
	}
	if !reflect.DeepEqual(args.AudioStreams, []int{0, 2}) {
		t.Fatalf("AudioStreams = %v, want [0 2]", args.AudioStreams)
	}
	if args.Port != 0 {
		t.Fatalf("Port should be 0 when --web is off, got %d", args.Port)
	}
}

func TestConfigChainingAndCycleProtection(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()
	inner := writeConfigFile(t, dir, "inner.json", map[string]any{
		"codec":    "vp9",
		"audio_br": 64,
		"config":   filepath.Join(dir, "outer.json"), // cycle back to outer
	})
	outer := writeConfigFile(t, dir, "outer.json", map[string]any{
		"codec":  "x265",
		"config": inner,
	})

	args, err := ParseWithOptions([]string{"--config", outer, "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.Codec != "x265" || args.AudioBitrate != 64 {
		t.Fatalf("got codec=%q audio_br=%v, want x265 and 64", args.Codec, args.AudioBitrate)
	}
}

func TestConfigRejectsUnknownKeyWithSuggestion(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()
	cfgPath := writeConfigFile(t, dir, "bad.json", map[string]any{"target-filesize": 10})

	_, err := ParseWithOptions([]string{"--config", cfgPath, "file.mp4"}, opts)
	if err == nil {
		t.Fatal("expected unknown setting error")
	}
	if !strings.Contains(err.Error(), `unknown setting "target-filesize"`) ||
		!strings.Contains(err.Error(), `Did you mean "target_filesize"?`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestConfigRejectsInvalidCodecInNestedFile(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()
	inner := writeConfigFile(t, dir, "inner.json", map[string]any{"codec": "bogus"})
	outer := writeConfigFile(t, dir, "outer.json", map[string]any{"config": inner})

	_, err := ParseWithOptions([]string{"--config", outer, "file.mp4"}, opts)
	if err == nil || !strings.Contains(err.Error(), inner) || !strings.Contains(err.Error(), "invalid choice") {
		t.Fatalf("expected nested file codec error, got %v", err)
	}
}

func TestDefaultConfigDiscovery(t *testing.T) {
	opts, logs := testOptions(t)
	baseDir := t.TempDir()
	appDir := filepath.Join(baseDir, "ffmpeg4discord")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeConfigFile(t, appDir, "ffmpeg4discord.json", map[string]any{"codec": "vp9"})
	opts.UserConfigDir = func() (string, error) { return baseDir, nil }

	args, err := ParseWithOptions([]string{"file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.Codec != "vp9" {
		t.Fatalf("Codec = %q, want vp9 from default config", args.Codec)
	}
	if !strings.Contains(logs.String(), "default config file found") {
		t.Fatalf("expected log message about default config, got: %s", logs.String())
	}
}

func TestDefaultConfigSkippedWithNoConfig(t *testing.T) {
	opts, _ := testOptions(t)
	baseDir := t.TempDir()
	appDir := filepath.Join(baseDir, "ffmpeg4discord")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeConfigFile(t, appDir, "ffmpeg4discord.json", map[string]any{"codec": "vp9"})
	opts.UserConfigDir = func() (string, error) { return baseDir, nil }

	args, err := ParseWithOptions([]string{"--no-config", "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.Codec != "x264" {
		t.Fatalf("Codec = %q, want x264 when --no-config is set", args.Codec)
	}
}

func TestPortAssignmentAndConflictRetry(t *testing.T) {
	opts, logs := testOptions(t)
	picks := []int{5555, 5678}
	pickIdx := 0
	opts.IsPortInUse = func(port int) bool { return port == 5555 }
	opts.RandPort = func() int {
		p := picks[pickIdx]
		pickIdx++
		return p
	}

	args, err := ParseWithOptions([]string{"--no-config", "--web", "-p", "5555", "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.Port != 5678 {
		t.Fatalf("Port = %d, want 5678", args.Port)
	}
	if !strings.Contains(logs.String(), "Port 5555 is already in use") {
		t.Fatalf("expected port conflict warning, got: %s", logs.String())
	}
}

func TestIsPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if !IsPortInUse(port) {
		_ = ln.Close()
		t.Fatalf("expected port %d to report in use", port)
	}
	_ = ln.Close()
	if IsPortInUse(port) {
		t.Fatalf("expected closed port %d to report free", port)
	}
}

func TestParseAstreams(t *testing.T) {
	valid := []struct {
		name    string
		raw     any
		want    []int
		wantSet bool
	}{
		{"csv with duplicates", "0, 2,2", []int{0, 2}, true},
		{"empty string", "", nil, false},
		{"nil", nil, nil, false},
		{"json array", []any{"0", float64(2), "2"}, []int{0, 2}, true},
		{"empty json array", []any{}, []int{}, true},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, set, err := parseAstreams(tc.raw)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if set != tc.wantSet || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got (%v, %v), want (%v, %v)", got, set, tc.want, tc.wantSet)
			}
		})
	}

	invalid := []any{"0, no", "0,-1", "0,,1", "1.5", []any{"nope"}, []any{float64(-1)}, []any{float64(1.5)}, 42}
	for _, raw := range invalid {
		if _, _, err := parseAstreams(raw); err == nil {
			t.Fatalf("expected error for %v", raw)
		}
	}
}

func TestConfigInvalidJSONAndMissingFile(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()

	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{invalid json}"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := ParseWithOptions([]string{"--config", badJSON, "file.mp4"}, opts); err == nil {
		t.Fatal("expected JSON parse error")
	}

	if _, err := ParseWithOptions([]string{"--config", filepath.Join(dir, "missing.json"), "file.mp4"}, opts); err == nil {
		t.Fatal("expected missing config error")
	}
}

func TestConfigTypeErrors(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()

	cases := []map[string]any{
		{"output": 123},
		{"target_filesize": "ten"},
		{"audio_br": "loud"},
		{"framerate": 29.97},
		{"approx": "yes"},
		{"no_audio": "yes"},
		{"web": "yes"},
		{"port": "5000"},
		{"config": 123},
		{"crop": 123},
		{"resolution": true},
		{"from": true},
	}
	for i, data := range cases {
		path := writeConfigFile(t, dir, "type_"+string(rune('a'+i))+".json", data)
		if _, err := ParseWithOptions([]string{"--config", path, "file.mp4"}, opts); err == nil {
			t.Fatalf("case %v: expected type error", data)
		}
	}
}

func TestConfigAppliesAllSettings(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "all.json", map[string]any{
		"output":         "out",
		"filename_times": true,
		"approx":         true,
		"dry_run":        true,
		"from":           10,
		"to":             "00:00:30",
		"verbose":        true,
		"crop":           "0x0x640x360",
		"no_audio":       true,
		"amix":           true,
		"amix_normalize": true,
		"web":            true,
		"port":           5123,
	})
	args, err := ParseWithOptions([]string{"--config", path, "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !args.DryRun || !args.Verbose || !args.NoAudio || !args.Amix || !args.AmixNormalize || !args.Web || args.Port != 5123 || args.Start != "10" || args.End != "00:00:30" || args.Crop != "0x0x640x360" {
		t.Fatalf("not all config fields applied: %+v", args)
	}
}
