package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zfleeman/ffmpeg4discord/internal/encode"
)

func testOptions(t *testing.T) (parseOptions, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	return parseOptions{
		goos: "linux",
		userConfigDir: func() (string, error) {
			return t.TempDir(), nil
		},
		stderr: &bytes.Buffer{},
		logger: log.New(&logs, "", 0),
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
	_, err := parseWithOptions([]string{"--no-config"}, opts)
	if err == nil || !strings.Contains(err.Error(), "missing input filename") {
		t.Fatalf("expected missing filename error, got %v", err)
	}
}

func TestParseHintWhenFlagsFollowFilename(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := parseWithOptions([]string{"clip.mp4", "-s", "10"}, opts)
	if err == nil || !strings.Contains(err.Error(), "flags must come before the filename") {
		t.Fatalf("expected flag-order hint, got %v", err)
	}
}

func TestParseRejectsExtraPositionals(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := parseWithOptions([]string{"a.mp4", "b.mp4"}, opts)
	if err == nil || !strings.Contains(err.Error(), "expected 1 input filename") {
		t.Fatalf("expected extra positional error, got %v", err)
	}
}

func TestParseHelpReturnsErrHelp(t *testing.T) {
	opts, _ := testOptions(t)
	var stderr bytes.Buffer
	opts.stderr = &stderr
	_, err := parseWithOptions([]string{"--help"}, opts)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	if !strings.Contains(stderr.String(), "Usage: ff4d [flags] <filename>") {
		t.Fatalf("expected usage header in stderr, got:\n%s", stderr.String())
	}
}

func TestParseDefaults(t *testing.T) {
	opts, _ := testOptions(t)
	args, err := parseWithOptions([]string{"--no-config", "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Args{
		Filename: "file.mp4",
		Settings: encode.Settings{
			TargetFilesize: 20,
			AudioBitrate:   96,
			Codec:          "x264",
		},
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
	args, err := parseWithOptions(argv, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Args{
		Filename: "file.mp4",
		Approx:   true,
		DryRun:   true,
		Web:      true,
		Port:     5050,
		Settings: encode.Settings{
			Output:          "outdir",
			FilenameTimes:   true,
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
		},
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got  %+v\nwant %+v", args, want)
	}
}

func TestParseRejectsUnknownCodecAndPlatformMismatch(t *testing.T) {
	opts, _ := testOptions(t)
	opts.goos = "linux"

	for _, codec := range []string{"invalid_codec", "h264_videotoolbox", "h264_amf"} {
		_, err := parseWithOptions([]string{"--no-config", "-c", codec, "file.mp4"}, opts)
		if err == nil || !strings.Contains(err.Error(), "invalid codec") {
			t.Fatalf("codec %q: expected invalid codec error, got %v", codec, err)
		}
	}
}

func TestParseRejectsConfigAndNoConfigTogether(t *testing.T) {
	opts, _ := testOptions(t)
	_, err := parseWithOptions([]string{"--config", "a.json", "--no-config", "file.mp4"}, opts)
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
	args, err := parseWithOptions([]string{
		"--config", cfgPath,
		"-s", "20",
		"--approx=false",
		"-c", "x264",
		"file.mp4",
	}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.TargetFilesize != 20 || args.Approx || args.Codec != "x264" {
		t.Fatalf("CLI did not beat config: %+v", args)
	}
	if args.Output != "mydir" || args.AudioBitrate != 128 || args.Resolution != "720" || args.Framerate != 60 {
		t.Fatalf("config fields not applied: %+v", args)
	}
	if !reflect.DeepEqual(args.AudioStreams, []int{0, 2}) || !args.AudioStreamsSet {
		t.Fatalf("AudioStreams = %v (set=%v), want [0 2]", args.AudioStreams, args.AudioStreamsSet)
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

	args, err := parseWithOptions([]string{"--config", outer, "file.mp4"}, opts)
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

	_, err := parseWithOptions([]string{"--config", cfgPath, "file.mp4"}, opts)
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

	_, err := parseWithOptions([]string{"--config", outer, "file.mp4"}, opts)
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
	opts.userConfigDir = func() (string, error) { return baseDir, nil }

	args, err := parseWithOptions([]string{"file.mp4"}, opts)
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
	opts.userConfigDir = func() (string, error) { return baseDir, nil }

	args, err := parseWithOptions([]string{"--no-config", "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.Codec != "x264" {
		t.Fatalf("Codec = %q, want x264 when --no-config is set", args.Codec)
	}
}

func TestParseAstreamsAndFlexTypes(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()

	// Empty array in config sets AudioStreamsSet=true with empty slice; string CSV works too.
	emptyCfg := writeConfigFile(t, dir, "empty.json", map[string]any{"astreams": []any{}})
	args, err := parseWithOptions([]string{"--config", emptyCfg, "file.mp4"}, opts)
	if err != nil || !args.AudioStreamsSet || len(args.AudioStreams) != 0 {
		t.Fatalf("empty astreams: got (%v, set=%v, err=%v)", args.AudioStreams, args.AudioStreamsSet, err)
	}

	csvCfg := writeConfigFile(t, dir, "csv.json", map[string]any{"astreams": "0, 2,2"})
	argsCSV, err := parseWithOptions([]string{"--config", csvCfg, "file.mp4"}, opts)
	if err != nil || !reflect.DeepEqual(argsCSV.AudioStreams, []int{0, 2}) {
		t.Fatalf("csv astreams: got (%v, err=%v)", argsCSV.AudioStreams, err)
	}

	for _, bad := range []string{"0, no", "0,-1", "0,,1", "1.5"} {
		if _, _, err := parseAstreamsCSV(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestConfigInvalidJSONMissingAndTypeErrors(t *testing.T) {
	opts, _ := testOptions(t)
	dir := t.TempDir()

	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{invalid json}"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := parseWithOptions([]string{"--config", badJSON, "file.mp4"}, opts); err == nil {
		t.Fatal("expected JSON parse error")
	}

	if _, err := parseWithOptions([]string{"--config", filepath.Join(dir, "missing.json"), "file.mp4"}, opts); err == nil {
		t.Fatal("expected missing config error")
	}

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
		{"astreams": 42},
		{"astreams": []any{"nope"}},
		{"astreams": []any{1.5}},
	}
	for i, data := range cases {
		path := writeConfigFile(t, dir, "type_"+string(rune('a'+i))+".json", data)
		if _, err := parseWithOptions([]string{"--config", path, "file.mp4"}, opts); err == nil {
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
	args, err := parseWithOptions([]string{"--config", path, "file.mp4"}, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !args.DryRun || !args.Verbose || !args.NoAudio || !args.Amix || !args.AmixNormalize || !args.Web || args.Port != 5123 || args.Start != "10" || args.End != "00:00:30" || args.Crop != "0x0x640x360" {
		t.Fatalf("not all config fields applied: %+v", args)
	}
}
