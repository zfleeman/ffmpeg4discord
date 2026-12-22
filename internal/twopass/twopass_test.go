package twopass

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	probeJSON []byte
	probeErr  error
	calls     [][]string
	runErr    func(callIndex int, args []string) error
}

func (f *fakeRunner) Probe(_ context.Context, _ string) ([]byte, error) {
	if f.probeErr != nil {
		return nil, f.probeErr
	}
	return f.probeJSON, nil
}

func (f *fakeRunner) RunFFmpeg(_ context.Context, args []string) error {
	idx := len(f.calls)
	copied := append([]string(nil), args...)
	f.calls = append(f.calls, copied)
	if f.runErr != nil {
		return f.runErr(idx, copied)
	}
	return nil
}

func defaultProbeMap() map[string]any {
	return map[string]any{
		"program_version": map[string]any{
			"version":       "9.0.1",
			"configuration": "",
		},
		"format": map[string]any{
			"duration": "120.0",
			"size":     "53000000",
		},
		"streams": []any{
			map[string]any{
				"codec_type":   "video",
				"width":        1920,
				"height":       1080,
				"r_frame_rate": "30/1",
				"index":        0,
			},
			map[string]any{
				"codec_type": "audio",
				"bit_rate":   "128000",
				"index":      1,
			},
		},
	}
}

func newTestTwoPass(
	t *testing.T,
	filename string,
	mutateProbe func(map[string]any),
	opts ...func(*Options, *fakeRunner),
) (*TwoPass, *fakeRunner, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	probe := defaultProbeMap()
	if mutateProbe != nil {
		mutateProbe(probe)
	}
	raw, err := json.Marshal(probe)
	if err != nil {
		t.Fatalf("marshal probe: %v", err)
	}

	runner := &fakeRunner{probeJSON: raw}
	var stdout, logs bytes.Buffer
	tpOpts := Options{
		Runner:   runner,
		GOOS:     "linux",
		Now:      func() time.Time { return time.Date(2026, 5, 3, 23, 56, 8, 0, time.UTC) },
		FileSize: func(string) (int64, error) { return 10 * 1024 * 1024, nil },
		Stdout:   &stdout,
		Logger:   log.New(&logs, "", 0),
	}
	for _, fn := range opts {
		fn(&tpOpts, runner)
	}
	tp, err := NewWithOptions(context.Background(), filename, tpOpts)
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}
	return tp, runner, &stdout, &logs
}

func makeSettings(fn func(*EncodeSettings)) EncodeSettings {
	s := EncodeSettings{
		TargetFilesize: 10,
		Output:         "output.mp4",
		Codec:          "x264",
	}
	if fn != nil {
		fn(&s)
	}
	return s
}

func flagValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	idx := slices.Index(args, flag)
	if idx == -1 || idx+1 >= len(args) {
		t.Fatalf("flag %q not found in args: %v", flag, args)
	}
	return args[idx+1]
}

// --- timestamp helpers ---

func TestSecondsFromTSString(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"01:02:03", 3723},
		{"00:00:00", 0},
		{"10:00:00", 36000},
		{"00:01:30.250", 90.25},
		{"1:30", 90},
		{"01:30.5", 90.5},
		{"90", 90},
		{"90.25", 90.25},
		{"5.750", 5.75},
		{"1:02:03.004", 3723.004},
	}
	for _, tc := range cases {
		got, err := SecondsFromTSString(tc.in)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", tc.in, err)
		}
		if math.Abs(got-tc.want) > 1e-6 {
			t.Fatalf("%q: got %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestSecondsFromTSStringInvalid(t *testing.T) {
	for _, bad := range []string{"", "abc", "1:2:3:4", "-5", "00:-1:00", "1::2", "inf", "nan"} {
		_, err := SecondsFromTSString(bad)
		var se *SettingError
		if !errors.As(err, &se) || !strings.Contains(err.Error(), "Invalid time") {
			t.Fatalf("%q: expected SettingError with 'Invalid time', got %v", bad, err)
		}
	}
}

func TestSecondsToTimestamp(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{3723, "01:02:03"},
		{0, "00:00:00"},
		{36000, "10:00:00"},
		{90.25, "00:01:30.250"},
		{5.75, "00:00:05.750"},
		{1.9999999, "00:00:02"},
		{0.001, "00:00:00.001"},
	}
	for _, tc := range cases {
		if got := SecondsToTimestamp(tc.in); got != tc.want {
			t.Fatalf("%v: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseTime(t *testing.T) {
	cases := []struct {
		val      string
		duration float64
		want     float64
	}{
		{"75%", 60, 45},
		{"0%", 60, 0},
		{"100%", 60, 60},
		{"33.3%", 100, 33.3},
		{"12.34567%", 100, 12.346},
		{"00:00:10", 60, 10},
		{"90", 60, 90},
	}
	for _, tc := range cases {
		got, err := ParseTime(tc.val, tc.duration)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", tc.val, err)
		}
		if got != tc.want {
			t.Fatalf("%q: got %v, want %v", tc.val, got, tc.want)
		}
	}

	for _, bad := range []string{"abc%", "150%", "-5%", "abc"} {
		if _, err := ParseTime(bad, 60); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

// --- probe reading and rotation ---

func TestProbeValues(t *testing.T) {
	tp, _, _, _ := newTestTwoPass(t, "test.mp4", nil)
	if tp.Duration != 120 {
		t.Fatalf("Duration = %v, want 120", tp.Duration)
	}
	if math.Abs(tp.Ratio-1920.0/1080.0) > 1e-6 {
		t.Fatalf("Ratio = %v", tp.Ratio)
	}
	if tp.InitFramerate != 30 {
		t.Fatalf("InitFramerate = %d, want 30", tp.InitFramerate)
	}
	if tp.SourceAudioBR != 128000 {
		t.Fatalf("SourceAudioBR = %v, want 128000", tp.SourceAudioBR)
	}
	if math.Abs(tp.InputFilesize-50.54) > 0.02 {
		t.Fatalf("InputFilesize = %v, want ~50.54", tp.InputFilesize)
	}
}

func TestRotationSwapsDimensions(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{
			name: "side_data_list -90",
			mutate: func(p map[string]any) {
				v := p["streams"].([]any)[0].(map[string]any)
				v["side_data_list"] = []any{map[string]any{"side_data_type": "Display Matrix", "rotation": -90}}
			},
		},
		{
			name: "tags rotate 90",
			mutate: func(p map[string]any) {
				v := p["streams"].([]any)[0].(map[string]any)
				v["tags"] = map[string]any{"rotate": "90"}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tp, _, _, _ := newTestTwoPass(t, "phone.mov", tc.mutate)
			if tp.Width != 1080 || tp.Height != 1920 {
				t.Fatalf("got %dx%d, want 1080x1920", tp.Width, tp.Height)
			}
			// Crop checks must use rotated dimensions.
			if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Crop = "0x0x1080x1920" }), RunOptions{DryRun: true}); err != nil {
				t.Fatalf("valid rotated crop failed: %v", err)
			}
			if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Crop = "0x0x1920x1080" }), RunOptions{DryRun: true}); err == nil || !strings.Contains(err.Error(), "past the edge of the 1080x1920 video") {
				t.Fatalf("expected rotated crop bounds error, got %v", err)
			}
		})
	}
}

func TestSourceAudioFallbackAndNoAudioWarning(t *testing.T) {
	tp, _, _, _ := newTestTwoPass(t, "clip.mkv", func(p map[string]any) {
		delete(p["streams"].([]any)[1].(map[string]any), "bit_rate")
	})
	if tp.SourceAudioBR != FallbackAudioBitrate {
		t.Fatalf("SourceAudioBR = %v, want %d", tp.SourceAudioBR, FallbackAudioBitrate)
	}

	tpNoAudio, _, _, logs := newTestTwoPass(t, "silent.mp4", func(p map[string]any) {
		p["streams"] = p["streams"].([]any)[:1]
	})
	if tpNoAudio.SourceAudioBR != 0 || len(tpNoAudio.AudioStreams) != 0 {
		t.Fatalf("expected no audio, got br=%v count=%d", tpNoAudio.SourceAudioBR, len(tpNoAudio.AudioStreams))
	}
	if !strings.Contains(strings.ToLower(logs.String()), "no audio stream found") {
		t.Fatalf("expected no audio warning, got %q", logs.String())
	}
}

// --- trim times ---

func TestClipTimesAndFilenameTimes(t *testing.T) {
	tp, _, _, _ := newTestTwoPass(t, "test.mp4", nil)
	cases := []struct {
		start, end string
		wantSS     string
		wantTo     string
	}{
		{"00:00:10", "00:01:00", "00:00:10", "00:01:00"},
		{"", "00:01:00", "00:00:00", "00:01:00"},
		{"00:00:10", "", "00:00:10", "00:02:00"},
		{"", "", "00:00:00", "00:02:00"},
		{"50%", "75%", "00:01:00", "00:01:30"},
		{"1:05.5", "90.25", "00:01:05.500", "00:01:30.250"},
	}
	for _, tc := range cases {
		s, e, err := tp.ClipTimes(makeSettings(func(es *EncodeSettings) {
			es.Start = tc.start
			es.End = tc.end
		}))
		if err != nil {
			t.Fatalf("start=%q end=%q: unexpected error: %v", tc.start, tc.end, err)
		}
		if SecondsToTimestamp(s) != tc.wantSS || SecondsToTimestamp(e) != tc.wantTo {
			t.Fatalf("got (%s, %s), want (%s, %s)", SecondsToTimestamp(s), SecondsToTimestamp(e), tc.wantSS, tc.wantTo)
		}
	}

	if _, _, err := tp.ClipTimes(makeSettings(func(es *EncodeSettings) {
		es.Start = "00:00:20"
		es.End = "00:00:10"
	})); err == nil || !strings.Contains(err.Error(), "Time Paradox") {
		t.Fatalf("expected Time Paradox error, got %v", err)
	}

	fnCases := []struct {
		filename       string
		wantS, wantE   float64
		expectWarnText string
	}{
		{"000010-000030.mp4", 10, 30, ""},
		{"000010.mp4", 10, 120, ""},
		{"badname.mp4", 0, 120, "invalid time format"},
	}
	for _, tc := range fnCases {
		tpFn, _, _, logs := newTestTwoPass(t, tc.filename, nil)
		s, e, err := tpFn.ClipTimes(makeSettings(func(es *EncodeSettings) { es.FilenameTimes = true }))
		if err != nil || s != tc.wantS || e != tc.wantE {
			t.Fatalf("%s: got (%v, %v, %v), want (%v, %v)", tc.filename, s, e, err, tc.wantS, tc.wantE)
		}
		if tc.expectWarnText != "" && !strings.Contains(strings.ToLower(logs.String()), tc.expectWarnText) {
			t.Fatalf("%s: expected warning %q, got %q", tc.filename, tc.expectWarnText, logs.String())
		}
	}
}

// --- bitrate targets ---

func TestBitrateTargets(t *testing.T) {
	tp, _, _, _ := newTestTwoPass(t, "test.mp4", nil)
	bt, err := tp.bitrateTargets(makeSettings(nil), 100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bt.video != 691000 || bt.minrate != 345500 || bt.maxrate != 1001950 || bt.bufsize != 1382000 {
		t.Fatalf("unexpected bitrateTargets: %+v", bt)
	}

	// Audio uses the whole budget -> SettingError
	_, err = tp.bitrateTargets(makeSettings(func(s *EncodeSettings) {
		s.TargetFilesize = 20
		s.AudioBitrate = 96
	}), 1800)
	var se *SettingError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "no bitrate left for video") {
		t.Fatalf("expected bitrate budget error, got %v", err)
	}

	// Same budget without audio leaves 91 kbps for video.
	btNoAudio, err := tp.bitrateTargets(makeSettings(func(s *EncodeSettings) {
		s.TargetFilesize = 20
		s.AudioBitrate = 96
		s.NoAudio = true
	}), 1800)
	if err != nil || btNoAudio.video != 91000 {
		t.Fatalf("got (%+v, %v), want video=91000", btNoAudio, err)
	}
}

// --- FFmpeg version detection & HDR tone mapping ---

func TestFPSModeFlag(t *testing.T) {
	cases := []struct {
		version string
		want    string
	}{
		{"9.0.1", "fps_mode"},
		{"5.0.1", "fps_mode"},
		{"n7.1", "fps_mode"},
		{"4.4.2-0ubuntu0.22.04.1", "vsync"},
		{"n4.4", "vsync"},
		{"N-119043-g1234567", "fps_mode"},
		{"", "fps_mode"},
	}
	for _, tc := range cases {
		probe := ProbeData{ProgramVersion: ProgramVersion{Version: tc.version}}
		if got := FPSModeFlag(probe); got != tc.want {
			t.Fatalf("version %q: got %q, want %q", tc.version, got, tc.want)
		}
	}
}

func TestTonemapFiltersAndHDRBehavior(t *testing.T) {
	zscaleProbe := ProbeData{ProgramVersion: ProgramVersion{Version: "7.1", Configuration: "--enable-gpl --enable-libzimg"}}
	zchain := TonemapFilters(zscaleProbe)
	if len(zchain) != 5 || zchain[0].Name != "zscale" || zchain[3].Name != "tonemap" {
		t.Fatalf("unexpected zscale chain: %+v", zchain)
	}

	scaleProbe := ProbeData{ProgramVersion: ProgramVersion{Version: "8.1.2"}}
	schain := TonemapFilters(scaleProbe)
	if len(schain) != 4 || schain[0].Name != "scale" || schain[2].Name != "tonemap" {
		t.Fatalf("unexpected ffmpeg 8 scale chain: %+v", schain)
	}

	oldProbe := ProbeData{ProgramVersion: ProgramVersion{Version: "7.1"}}
	if got := TonemapFilters(oldProbe); got != nil {
		t.Fatalf("expected nil tonemap for old ffmpeg without libzimg, got %+v", got)
	}

	// HDR input on ffmpeg 8 gets tonemapped and tagged bt709.
	tpHDR, runner, _, _ := newTestTwoPass(t, "hdr.mp4", func(p map[string]any) {
		p["streams"].([]any)[0].(map[string]any)["color_transfer"] = "smpte2084"
	})
	if _, err := tpHDR.Run(context.Background(), makeSettings(nil), RunOptions{}); err != nil {
		t.Fatalf("HDR run failed: %v", err)
	}
	pass2 := runner.calls[1]
	if !strings.Contains(flagValue(t, pass2, "-filter_complex"), "tonemap=tonemap=mobius:desat=0") {
		t.Fatalf("expected tonemap in filter_complex: %v", pass2)
	}
	if flagValue(t, pass2, "-color_trc") != "bt709" || flagValue(t, pass2, "-colorspace") != "bt709" {
		t.Fatalf("expected bt709 tags in pass2: %v", pass2)
	}

	// Old ffmpeg with HDR warns and skips.
	tpOldHDR, _, _, logs := newTestTwoPass(t, "hdr.mp4", func(p map[string]any) {
		p["program_version"].(map[string]any)["version"] = "7.1"
		p["streams"].([]any)[0].(map[string]any)["color_transfer"] = "arib-std-b67"
	})
	if tpOldHDR.Tonemap != nil || !strings.Contains(logs.String(), "HDR") {
		t.Fatalf("expected HDR warning and nil tonemap, got tonemap=%v logs=%q", tpOldHDR.Tonemap, logs.String())
	}
}

// --- codec profiles, filters, pass args ---

func TestAvailableCodecsForOS(t *testing.T) {
	cases := []struct {
		goos string
		want []string
	}{
		{"darwin", []string{"h264_videotoolbox", "hevc_videotoolbox"}},
		{"windows", []string{"h264_amf", "hevc_amf", "av1_amf"}},
		{"linux", []string{"h264_vaapi", "av1_vaapi"}},
	}
	for _, tc := range cases {
		codecs := AvailableCodecsForOS(tc.goos)
		var osSpecific []string
		for _, c := range codecs {
			if strings.Contains(c, "videotoolbox") || strings.Contains(c, "amf") || strings.Contains(c, "vaapi") {
				osSpecific = append(osSpecific, c)
			}
		}
		if !reflect.DeepEqual(osSpecific, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.goos, osSpecific, tc.want)
		}
		for _, common := range []string{"x264", "h264_nvenc", "av1_nvenc"} {
			if !slices.Contains(codecs, common) {
				t.Fatalf("%s: missing common codec %q", tc.goos, common)
			}
		}
	}
}

func TestRunAllCodecsPassBehavior(t *testing.T) {
	for _, profile := range CodecProfiles {
		t.Run(profile.Name, func(t *testing.T) {
			tp, runner, _, _ := newTestTwoPass(t, "test.mp4", nil)
			res, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) {
				s.Codec = profile.Name
				if profile.Name == "vp9" {
					s.Output = "output.webm"
				}
			}), RunOptions{})
			if err != nil {
				t.Fatalf("Run failed: %v", err)
			}

			wantPasses := 2
			if profile.Hardware {
				wantPasses = 1
			}
			if len(runner.calls) != wantPasses || len(res.Commands) != wantPasses {
				t.Fatalf("got %d calls / %d commands, want %d", len(runner.calls), len(res.Commands), wantPasses)
			}

			// Every pass enforces constant frame rate.
			for _, args := range runner.calls {
				if flagValue(t, args, "-fps_mode") != "cfr" {
					t.Fatalf("expected -fps_mode cfr in %v", args)
				}
			}

			last := runner.calls[len(runner.calls)-1]
			if flagValue(t, last, "-c:v") != profile.Encoder {
				t.Fatalf("expected -c:v %s, got %v", profile.Encoder, last)
			}

			// Faststart on MP4 outputs only (never VP9/WebM, never pass 1).
			hasFaststart := slices.Contains(last, "-movflags") && flagValue(t, last, "-movflags") == "+faststart"
			if hasFaststart != (profile.Name != "vp9") {
				t.Fatalf("faststart = %v for codec %s", hasFaststart, profile.Name)
			}
			if !profile.Hardware && slices.Contains(runner.calls[0], "-movflags") {
				t.Fatalf("pass 1 should not include -movflags")
			}

			// VA-API uploads nv12 to GPU instead of setting -pix_fmt yuv420p.
			if profile.VAAPI {
				if slices.Contains(last, "-pix_fmt") {
					t.Fatalf("VA-API should not set -pix_fmt: %v", last)
				}
				if flagValue(t, last, "-init_hw_device") != "vaapi=va" || flagValue(t, last, "-filter_hw_device") != "va" {
					t.Fatalf("missing VA-API hw device args: %v", last)
				}
				graph := flagValue(t, last, "-filter_complex")
				if !strings.Contains(graph, "format=nv12,hwupload") {
					t.Fatalf("missing VA-API upload in filter_complex: %s", graph)
				}
			} else if flagValue(t, last, "-pix_fmt") != "yuv420p" {
				t.Fatalf("expected -pix_fmt yuv420p for %s", profile.Name)
			}

			// Displayed commands must never leak the temporary stats folder.
			for _, cmd := range res.Commands {
				if strings.Contains(cmd, "ff4d-") || strings.Contains(cmd, "passlogfile") {
					t.Fatalf("command leaked temp stats path: %s", cmd)
				}
			}
		})
	}
}

func TestNVENCAndOldFFmpegPresetsAndVsync(t *testing.T) {
	// Modern ffmpeg gets NVENC preset p7.
	tp, runner, _, _ := newTestTwoPass(t, "test.mp4", nil)
	if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Codec = "h264_nvenc" }), RunOptions{}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if flagValue(t, runner.calls[0], "-preset") != "p7" {
		t.Fatalf("expected -preset p7, got %v", runner.calls[0])
	}

	// FFmpeg 4.x uses -vsync cfr and omits NVENC -preset p7.
	tpOld, runnerOld, _, _ := newTestTwoPass(t, "test.mp4", func(p map[string]any) {
		p["program_version"].(map[string]any)["version"] = "4.4.2"
	})
	if _, err := tpOld.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Codec = "h264_nvenc" }), RunOptions{}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if flagValue(t, runnerOld.calls[0], "-vsync") != "cfr" {
		t.Fatalf("expected -vsync cfr on ffmpeg 4.4")
	}
	if slices.Contains(runnerOld.calls[0], "-preset") {
		t.Fatalf("expected no -preset on ffmpeg 4.4 NVENC: %v", runnerOld.calls[0])
	}
}

func TestScalingCropAndAudioFilters(t *testing.T) {
	scaleCases := []struct {
		res  string
		crop string
		want string
	}{
		{"1280x720", "", "scale=1280:720"},
		{"720", "", "scale=-2:720"},
		{"50%", "", "scale=-2:540"},
		{"33%", "", "scale=-2:356"},
		{"50%", "0x0x1280x720", "scale=-2:360"},
	}
	for _, tc := range scaleCases {
		tp, runner, _, _ := newTestTwoPass(t, "test.mp4", nil)
		_, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) {
			s.Resolution = tc.res
			s.Crop = tc.crop
		}), RunOptions{})
		if err != nil {
			t.Fatalf("res=%q crop=%q: %v", tc.res, tc.crop, err)
		}
		graph := flagValue(t, runner.calls[1], "-filter_complex")
		if !strings.Contains(graph, tc.want) {
			t.Fatalf("res=%q crop=%q: expected %q in %q", tc.res, tc.crop, tc.want, graph)
		}
	}

	// Audio mixing with selected streams.
	tpMulti, runnerMulti, _, _ := newTestTwoPass(t, "test.mp4", func(p map[string]any) {
		streams := p["streams"].([]any)
		streams = append(streams,
			map[string]any{"codec_type": "audio", "bit_rate": "128000", "index": 2},
			map[string]any{"codec_type": "audio", "bit_rate": "128000", "index": 3},
		)
		p["streams"] = streams
	})
	_, err := tpMulti.Run(context.Background(), makeSettings(func(s *EncodeSettings) {
		s.Amix = true
		s.AmixNormalize = true
		s.AudioStreams = []int{0, 2}
		s.AudioStreamsSet = true
	}), RunOptions{})
	if err != nil {
		t.Fatalf("amix run: %v", err)
	}
	graph := flagValue(t, runnerMulti.calls[1], "-filter_complex")
	if !strings.Contains(graph, "[0:a:0][0:a:2]amix=inputs=2:normalize=1[aout]") {
		t.Fatalf("unexpected amix graph: %s", graph)
	}
	if !slices.Contains(runnerMulti.calls[1], "[aout]") {
		t.Fatalf("expected [aout] map in %v", runnerMulti.calls[1])
	}
}

func TestValidationErrors(t *testing.T) {
	tp, _, _, _ := newTestTwoPass(t, "test.mp4", nil)
	cases := []struct {
		name    string
		mutate  func(*EncodeSettings)
		wantMsg string
	}{
		{"target > input", func(s *EncodeSettings) { s.TargetFilesize = 51 }, "larger than the input file"},
		{"odd resolution x264", func(s *EncodeSettings) { s.Resolution = "1280x721" }, "x264 needs an even width and height"},
		{"odd height x265", func(s *EncodeSettings) { s.Codec = "x265"; s.Resolution = "721" }, "x265 needs an even width and height"},
		{"bad resolution", func(s *EncodeSettings) { s.Resolution = "720p" }, "Invalid Resolution"},
		{"zero percent", func(s *EncodeSettings) { s.Resolution = "0%" }, "Invalid Resolution"},
		{"odd crop x265", func(s *EncodeSettings) { s.Codec = "x265"; s.Crop = "0x0x641x360" }, "x265 needs an even width and height"},
		{"crop past right edge", func(s *EncodeSettings) { s.Crop = "0x0x1921x1080" }, "goes past the edge of the 1920x1080 video"},
		{"audio track out of bounds", func(s *EncodeSettings) { s.AudioStreams = []int{3}; s.AudioStreamsSet = true }, "Audio track 3 doesn't exist"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tp.Run(context.Background(), makeSettings(tc.mutate), RunOptions{DryRun: true})
			var se *SettingError
			if !errors.As(err, &se) || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("got %v, want SettingError containing %q", err, tc.wantMsg)
			}
		})
	}
}

func TestX265StatsPathEscapingAndPassReuse(t *testing.T) {
	got := escapeX265Path("C:/Users/O'Brien/Temp/ff4d-abc")
	want := `C\:/Users/O\'Brien/Temp/ff4d-abc/x265_2pass.log`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	tp, runner, _, _ := newTestTwoPass(t, "test.mp4", nil)
	dir := t.TempDir()
	if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Codec = "x265" }), RunOptions{LogDir: dir}); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Codec = "x265"; s.TargetFilesize = 8 }), RunOptions{LogDir: dir, ReuseFirstPass: true}); err != nil {
		t.Fatalf("reuse run: %v", err)
	}
	if len(runner.calls) != 3 {
		t.Fatalf("expected 3 total ffmpeg calls (pass1, pass2, reused pass2), got %d", len(runner.calls))
	}
	p1 := flagValue(t, runner.calls[0], "-x265-params")
	p3 := flagValue(t, runner.calls[2], "-x265-params")
	if strings.SplitN(p1, ":stats=", 2)[1] != strings.SplitN(p3, ":stats=", 2)[1] {
		t.Fatalf("reused pass2 stats path mismatch: %q vs %q", p1, p3)
	}
}

func TestCommandForDisplayQuoting(t *testing.T) {
	args := []string{"-i", `C:\Videos\my clip.mp4`, "-filter_complex", "[0]scale=1280:-2[s0]", "-metadata", `title="x"`, "/dev/null"}
	unix := CommandForDisplayOS(args, "darwin")
	wantUnix := `ffmpeg -i 'C:\Videos\my clip.mp4' -filter_complex '[0]scale=1280:-2[s0]' -metadata 'title="x"' /dev/null`
	if unix != wantUnix {
		t.Fatalf("unix:\n got: %s\nwant: %s", unix, wantUnix)
	}

	winArgs := append(append([]string(nil), args[:len(args)-1]...), "NUL")
	win := CommandForDisplayOS(winArgs, "windows")
	wantWin := `ffmpeg -i "C:\Videos\my clip.mp4" -filter_complex "[0]scale=1280:-2[s0]" -metadata "title=\"x\"" NUL`
	if win != wantWin {
		t.Fatalf("windows:\n got: %s\nwant: %s", win, wantWin)
	}
}

func TestOutputFilenameDirectoryAndSuffixFix(t *testing.T) {
	tp, _, _, logs := newTestTwoPass(t, "my clip.mp4", nil)
	dir := t.TempDir()

	resDir, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Output = dir }), RunOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dir output: %v", err)
	}
	if filepath.Dir(resDir.OutputFilename) != dir || !strings.HasPrefix(filepath.Base(resDir.OutputFilename), "small_my_clip_x264_") {
		t.Fatalf("unexpected generated filename: %s", resDir.OutputFilename)
	}

	resFix, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) {
		s.Output = filepath.Join(dir, "out.mp4")
		s.Codec = "vp9"
	}), RunOptions{DryRun: true})
	if err != nil {
		t.Fatalf("suffix fix: %v", err)
	}
	if !strings.HasSuffix(resFix.OutputFilename, ".webm") || !strings.Contains(logs.String(), "ends with .mp4") {
		t.Fatalf("expected .webm suffix fix and warning, got %s / %s", resFix.OutputFilename, logs.String())
	}
}

func TestRunLoopRetriesAndReusesFirstPass(t *testing.T) {
	sizes := []int64{15 * 1024 * 1024, 12 * 1024 * 1024, 9 * 1024 * 1024}
	sizeIdx := 0

	tp, runner, stdout, _ := newTestTwoPass(t, "test.mp4", nil, func(o *Options, _ *fakeRunner) {
		o.FileSize = func(string) (int64, error) {
			sz := sizes[sizeIdx]
			sizeIdx++
			return sz, nil
		}
	})

	dir := t.TempDir()
	var passEvents []string
	res, err := RunLoop(context.Background(), tp, makeSettings(func(s *EncodeSettings) {
		s.TargetFilesize = 10
		s.Output = filepath.Join(dir, "out.mp4")
	}), false, func(passName, _ string) {
		passEvents = append(passEvents, passName)
	})
	if err != nil {
		t.Fatalf("RunLoop failed: %v", err)
	}
	if math.Abs(res.OutputFilesize-9) > 0.01 {
		t.Fatalf("OutputFilesize = %v, want 9", res.OutputFilesize)
	}
	// Attempt 1 runs pass1 + pass2; attempts 2 and 3 reuse pass1 and run only pass2.
	wantPasses := []string{"first", "second", "second", "second"}
	if !reflect.DeepEqual(passEvents, wantPasses) || len(runner.calls) != 4 {
		t.Fatalf("passes = %v (calls=%d), want %v", passEvents, len(runner.calls), wantPasses)
	}
	// Every call shared one stats directory and it was deleted after RunLoop finished.
	logDir := filepath.Dir(flagValue(t, runner.calls[0], "-passlogfile"))
	if _, err := os.Stat(logDir); !os.IsNotExist(err) {
		t.Fatalf("expected temp log dir %s to be deleted", logDir)
	}
	if !strings.Contains(stdout.String(), "Reusing the first pass's stats") {
		t.Fatalf("expected reuse message in stdout: %s", stdout.String())
	}
}

func TestRunLoopApproxStopsAfterFirstAttempt(t *testing.T) {
	tp, runner, _, _ := newTestTwoPass(t, "test.mp4", nil, func(o *Options, _ *fakeRunner) {
		o.FileSize = func(string) (int64, error) { return 15 * 1024 * 1024, nil }
	})
	res, err := RunLoop(context.Background(), tp, makeSettings(func(s *EncodeSettings) { s.TargetFilesize = 10 }), true, nil)
	if err != nil {
		t.Fatalf("RunLoop approx: %v", err)
	}
	if math.Abs(res.OutputFilesize-15) > 0.01 || len(runner.calls) != 2 {
		t.Fatalf("got size=%v calls=%d, want 15 and 2", res.OutputFilesize, len(runner.calls))
	}
}

func TestFFmpegFailureReturnsFFmpegErrorWithHint(t *testing.T) {
	boom := errors.New("exit status 1")
	tp, _, _, _ := newTestTwoPass(t, "test.mp4", nil, func(_ *Options, r *fakeRunner) {
		r.runErr = func(int, []string) error { return boom }
	})
	_, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Codec = "h264_vaapi" }), RunOptions{})
	var ffErr *FFmpegError
	if !errors.As(err, &ffErr) {
		t.Fatalf("expected FFmpegError, got %v", err)
	}
	if !errors.Is(err, boom) || ffErr.PassName != "single" || !strings.Contains(ffErr.Error(), "vainfo") {
		t.Fatalf("unexpected FFmpegError: %v", ffErr)
	}
}

func TestFormatCommands(t *testing.T) {
	one := FormatCommands([]string{"ffmpeg -i a.mp4 out.mp4"})
	if !strings.Contains(one, "as a plain FFmpeg command:\n\nffmpeg -i a.mp4 out.mp4") {
		t.Fatalf("unexpected single command format: %s", one)
	}
	two := FormatCommands([]string{"ffmpeg -pass 1", "ffmpeg -pass 2"})
	if !strings.Contains(two, "runs FFmpeg twice):\n\nffmpeg -pass 1\n\nffmpeg -pass 2") {
		t.Fatalf("unexpected two-pass format: %s", two)
	}
}

func TestFramerateAspectRatioAndContextCancellation(t *testing.T) {
	tp, runner, _, logs := newTestTwoPass(t, "test.mp4", nil)

	// Lower framerate applies -r to both passes; higher framerate warns and keeps source.
	if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) { s.Framerate = 15 }), RunOptions{}); err != nil {
		t.Fatalf("lower fps run: %v", err)
	}
	if flagValue(t, runner.calls[0], "-r") != "15" || flagValue(t, runner.calls[1], "-r") != "15" {
		t.Fatalf("expected -r 15 on both passes")
	}

	if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) {
		s.Framerate = 60
		s.Resolution = "1280x800" // 16:10 mismatch against 16:9
		s.Verbose = true
	}), RunOptions{}); err != nil {
		t.Fatalf("higher fps run: %v", err)
	}
	if slices.Contains(runner.calls[2], "-r") {
		t.Fatalf("should not set -r when desired fps > source fps")
	}
	if !strings.Contains(strings.ToLower(logs.String()), "desired framerate") ||
		!strings.Contains(strings.ToLower(logs.String()), "aspect ratio does not match") {
		t.Fatalf("missing expected warnings: %s", logs.String())
	}

	// Empty explicit audio streams drops audio cleanly.
	if _, err := tp.Run(context.Background(), makeSettings(func(s *EncodeSettings) {
		s.AudioStreams = []int{}
		s.AudioStreamsSet = true
	}), RunOptions{}); err != nil {
		t.Fatalf("empty astreams run: %v", err)
	}
	last := runner.calls[len(runner.calls)-1]
	if slices.Contains(last, "0:a:0") {
		t.Fatalf("expected no audio map when astreams is explicitly empty: %v", last)
	}

	// Context cancellation stops immediately and returns context.Canceled instead of FFmpegError.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tpCancel, _, _, _ := newTestTwoPass(t, "test.mp4", nil, func(_ *Options, r *fakeRunner) {
		r.runErr = func(int, []string) error { return ctx.Err() }
	})
	_, err := tpCancel.Run(ctx, makeSettings(nil), RunOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestExecRunnerProbeErrorOnMissingFile(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	_, err := ExecRunner{}.Probe(context.Background(), filepath.Join(t.TempDir(), "missing.mp4"))
	if err == nil || !strings.Contains(err.Error(), "No such file") {
		t.Fatalf("expected ffprobe missing-file error, got %v", err)
	}
}

// TestRealEncodeLandsUnderTarget mirrors tests/test_twopass.py's slow real-ffmpeg integration test.
func TestRealEncodeLandsUnderTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real ffmpeg encode in -short mode")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}

	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")

	// Generate a 2-second noisy test pattern with tone so compression is non-trivial.
	gen := exec.Command(
		"ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=640x360:rate=30",
		"-f", "lavfi", "-i", "sine=duration=2",
		"-vf", "noise=alls=60:allf=t",
		"-b:v", "4M",
		"-loglevel", "error",
		clip,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate test clip: %v\n%s", err, out)
	}

	tp, err := New(context.Background(), clip)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	outPath := filepath.Join(dir, "small.mp4")
	res, err := RunLoop(context.Background(), tp, EncodeSettings{
		TargetFilesize: 0.5,
		Output:         outPath,
		Codec:          "x264",
		AudioBitrate:   96,
	}, false, nil)
	if err != nil {
		t.Fatalf("RunLoop: %v", err)
	}
	if _, err := os.Stat(res.OutputFilename); err != nil {
		t.Fatalf("output missing: %v", err)
	}
	if res.OutputFilesize >= 0.5 {
		t.Fatalf("output %.3f MiB did not land under 0.5 MiB", res.OutputFilesize)
	}
}
