package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"strings"
	"testing"

	"github.com/zfleeman/ffmpeg4discord/internal/cli"
	"github.com/zfleeman/ffmpeg4discord/internal/twopass"
	"github.com/zfleeman/ffmpeg4discord/internal/version"
	"github.com/zfleeman/ffmpeg4discord/internal/web"
)

type fakeProbeRunner struct{}

func (fakeProbeRunner) Probe(_ context.Context, _ string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"program_version": map[string]any{"version": "9.0.1", "configuration": ""},
		"format":          map[string]any{"duration": "120.0", "size": "53000000"},
		"streams": []any{
			map[string]any{"codec_type": "video", "width": 1920, "height": 1080, "r_frame_rate": "30/1", "index": 0},
			map[string]any{"codec_type": "audio", "bit_rate": "128000", "index": 1},
		},
	})
}

func (fakeProbeRunner) RunFFmpeg(_ context.Context, _ []string) error { return nil }

func makeTestDeps(args cli.Args) (appDeps, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	deps := appDeps{
		stdout: &stdout,
		stderr: &stderr,
		parseArgs: func([]string) (cli.Args, error) {
			return args, nil
		},
		checkUpdate: func(context.Context) version.Info {
			return version.Info{Current: "1.0.0", Latest: "1.0.0", ReleaseURL: version.ReleasesPageURL}
		},
		newTwoPass: func(ctx context.Context, filename string) (*twopass.TwoPass, error) {
			return twopass.NewWithOptions(ctx, filename, twopass.Options{Runner: fakeProbeRunner{}, GOOS: "linux"})
		},
		runLoop: func(_ context.Context, _ *twopass.TwoPass, _ twopass.EncodeSettings, _ bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
			return twopass.EncodeResult{
				OutputFilename: "output.mp4",
				OutputFilesize: 5,
				Commands:       []string{"ffmpeg -i file.mp4 output.mp4"},
			}, nil
		},
		serveWeb: func(context.Context, *web.Server, int) error { return nil },
	}
	return deps, &stdout, &stderr
}

func TestRunHelpExitsZero(t *testing.T) {
	deps, _, _ := makeTestDeps(cli.Args{})
	deps.parseArgs = func([]string) (cli.Args, error) { return cli.Args{}, flag.ErrHelp }
	if code := run(context.Background(), []string{"--help"}, deps); code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
}

func TestRunCLIEncodeAndUpdateBanner(t *testing.T) {
	deps, stdout, _ := makeTestDeps(cli.Args{
		Filename:       "clip.mp4",
		TargetFilesize: 10,
		Codec:          "x264",
	})
	deps.checkUpdate = func(context.Context) version.Info {
		return version.Info{Current: "1.0.0", Latest: "1.1.0", ReleaseURL: "https://example.com/release"}
	}

	if code := run(context.Background(), nil, deps); code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	out := stdout.String()
	for _, want := range []string{
		"ffmpeg4discord v1.0.0",
		"Update available: v1.1.0",
		"https://example.com/release",
		"ffmpeg -i file.mp4 output.mp4",
		"Your compressed video file (5MB)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
}

func TestRunDryRunPrintsCommandsWithoutEncoding(t *testing.T) {
	for _, approx := range []bool{false, true} {
		loopCalled := false
		deps, stdout, _ := makeTestDeps(cli.Args{
			Filename:       "clip.mp4",
			TargetFilesize: 10,
			Codec:          "x264",
			DryRun:         true,
			Approx:         approx,
		})
		deps.runLoop = func(_ context.Context, _ *twopass.TwoPass, _ twopass.EncodeSettings, _ bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
			loopCalled = true
			return twopass.EncodeResult{}, nil
		}

		if code := run(context.Background(), nil, deps); code != 0 {
			t.Fatalf("approx=%v: code=%d, want 0", approx, code)
		}
		if loopCalled {
			t.Fatalf("approx=%v: runLoop should not be called on dry run", approx)
		}
		hasRetryNote := strings.Contains(stdout.String(), "re-encodes it at a lower bitrate")
		if hasRetryNote == approx {
			t.Fatalf("approx=%v: retry note presence=%v", approx, hasRetryNote)
		}
	}
}

func TestRunWebModeWarningsAndValidation(t *testing.T) {
	servedPort := 0
	deps, _, stderr := makeTestDeps(cli.Args{
		Filename:       "clip.mp4",
		TargetFilesize: 10,
		Codec:          "x264",
		Web:            true,
		DryRun:         true,
		Port:           5123,
	})
	deps.serveWeb = func(_ context.Context, _ *web.Server, port int) error {
		servedPort = port
		return nil
	}

	if code := run(context.Background(), nil, deps); code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if servedPort != 5123 || !strings.Contains(stderr.String(), "--dry-run is ignored with --web") {
		t.Fatalf("port=%d stderr=%q", servedPort, stderr.String())
	}

	// Bad trim times prevent the web server from starting.
	badDeps, _, badStderr := makeTestDeps(cli.Args{
		Filename:       "clip.mp4",
		TargetFilesize: 10,
		Codec:          "x264",
		Start:          "00:01:00",
		End:            "00:00:10",
		Web:            true,
		Port:           5123,
	})
	called := false
	badDeps.serveWeb = func(context.Context, *web.Server, int) error {
		called = true
		return nil
	}
	if code := run(context.Background(), nil, badDeps); code != 1 || called || !strings.Contains(badStderr.String(), "Time Paradox") {
		t.Fatalf("code=%d called=%v stderr=%q", code, called, badStderr.String())
	}
}

func TestRunErrorsAndCancellation(t *testing.T) {
	// Probe failure returns exit code 1 with clean message.
	deps, _, stderr := makeTestDeps(cli.Args{Filename: "nope.mp4", TargetFilesize: 10, Codec: "x264"})
	deps.newTwoPass = func(context.Context, string) (*twopass.TwoPass, error) {
		return nil, errors.New("nope.mp4: No such file or directory")
	}
	if code := run(context.Background(), nil, deps); code != 1 || !strings.Contains(stderr.String(), "No such file") {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}

	// Context cancellation returns 130 (SIGINT).
	cancelDeps, _, cancelStderr := makeTestDeps(cli.Args{Filename: "clip.mp4", TargetFilesize: 10, Codec: "x264"})
	cancelDeps.runLoop = func(context.Context, *twopass.TwoPass, twopass.EncodeSettings, bool, twopass.PassCallback) (twopass.EncodeResult, error) {
		return twopass.EncodeResult{}, context.Canceled
	}
	if code := run(context.Background(), nil, cancelDeps); code != 130 || !strings.Contains(cancelStderr.String(), "Cancelled.") {
		t.Fatalf("code=%d stderr=%q", code, cancelStderr.String())
	}
}
