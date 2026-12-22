package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zfleeman/ffmpeg4discord/internal/twopass"
	"github.com/zfleeman/ffmpeg4discord/internal/version"
)

type stubRunner struct {
	probeJSON []byte
}

func (s stubRunner) Probe(_ context.Context, _ string) ([]byte, error) { return s.probeJSON, nil }
func (s stubRunner) RunFFmpeg(_ context.Context, _ []string) error     { return nil }

func makeWebFixture(
	t *testing.T,
	mutateProbe func(map[string]any),
	runLoop LoopFunc,
) (*Server, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "file.mp4")
	if err := os.WriteFile(videoPath, []byte("video bytes"), 0o600); err != nil {
		t.Fatalf("write video: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("not for the browser"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	probe := map[string]any{
		"program_version": map[string]any{"version": "9.0.1", "configuration": ""},
		"format":          map[string]any{"duration": "120.0", "size": "53000000"},
		"streams": []any{
			map[string]any{"codec_type": "video", "width": 1920, "height": 1080, "r_frame_rate": "30/1", "index": 0},
			map[string]any{"codec_type": "audio", "bit_rate": "128000", "index": 1},
		},
	}
	if mutateProbe != nil {
		mutateProbe(probe)
	}
	raw, err := json.Marshal(probe)
	if err != nil {
		t.Fatalf("marshal probe: %v", err)
	}

	var logs bytes.Buffer
	tp, err := twopass.NewWithOptions(context.Background(), videoPath, twopass.Options{
		Runner: stubRunner{probeJSON: raw},
		GOOS:   "linux",
		Logger: log.New(&logs, "", 0),
	})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}

	if runLoop == nil {
		runLoop = func(_ context.Context, _ *twopass.TwoPass, _ twopass.EncodeSettings, _ bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
			return twopass.EncodeResult{
				OutputFilename: filepath.Join(dir, "out.mp4"),
				OutputFilesize: 5,
				Commands:       []string{`ffmpeg -i "a b.mp4" out.mp4`},
			}, nil
		}
	}

	defaults := twopass.EncodeSettings{
		TargetFilesize: 10,
		Output:         dir,
		Codec:          "x264",
	}
	srv := NewServer(tp, defaults, false, version.Info{Current: "0.1.9", Latest: "0.1.9"}, ServerOptions{
		Codecs:  twopass.AvailableCodecsForOS("linux"),
		RunLoop: runLoop,
		Logger:  log.New(&logs, "", 0),
	})
	return srv, &logs, dir
}

func baseForm(dir string, overrides map[string][]string) url.Values {
	form := url.Values{
		"startTime":       {"10"},
		"endTime":         {"40"},
		"target_filesize": {"8"},
		"resolution":      {""},
		"crop":            {""},
		"output":          {filepath.Join(dir, "out.mp4")},
		"codec":           {"x264"},
		"framerate":       {""},
		"audio_br":        {"96"},
		"include_audio":   {"True"},
		"amix_mode":       {"off"},
	}
	for k, v := range overrides {
		if v == nil {
			delete(form, k)
		} else {
			form[k] = v
		}
	}
	return form
}

func doReq(h http.Handler, method, target string, form url.Values) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestIndexVideoAndIdleStatus(t *testing.T) {
	srv, _, _ := makeWebFixture(t, nil, nil)
	h := srv.Handler()

	rec := doReq(h, http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"ffmpeg4discord v0.1.9",
		`src="/video"`,
		`id="encodeForm" action="/encode" method="post" novalidate`,
		"const ENCODING = false;",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET / missing %q", want)
		}
	}

	// Verify SOURCE JSON injected by html/template matches SourceFacts.
	m := regexp.MustCompile(`const SOURCE = (\{.*\});`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("SOURCE JSON not found in page")
	}
	var facts SourceFacts
	if err := json.Unmarshal([]byte(m[1]), &facts); err != nil {
		t.Fatalf("unmarshal SOURCE: %v (raw: %s)", err, m[1])
	}
	if facts.Duration != 120 || facts.Width != 1920 || facts.Height != 1080 || facts.Framerate != 30 || facts.AudioTracks != 1 || facts.AudioKbps == nil || *facts.AudioKbps != 128 {
		t.Fatalf("unexpected SOURCE facts: %+v", facts)
	}

	// /video serves only the input file; sibling files return 404.
	vRec := doReq(h, http.MethodGet, "/video", nil)
	if vRec.Code != http.StatusOK || vRec.Body.String() != "video bytes" {
		t.Fatalf("GET /video: code=%d body=%q", vRec.Code, vRec.Body.String())
	}
	if secretRec := doReq(h, http.MethodGet, "/static/secret.txt", nil); secretRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for sibling file, got %d", secretRec.Code)
	}

	// /status starts idle.
	sRec := doReq(h, http.MethodGet, "/status", nil)
	if strings.TrimSpace(sRec.Body.String()) != `{"state":"idle"}` {
		t.Fatalf("GET /status = %s", sRec.Body.String())
	}
}

func TestEncodeSuccessBannerAndHTMLQuoting(t *testing.T) {
	var capturedSettings twopass.EncodeSettings
	var capturedApprox bool
	var dir string
	var srv *Server
	srv, _, dir = makeWebFixture(t, nil, func(_ context.Context, _ *twopass.TwoPass, settings twopass.EncodeSettings, approx bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
		capturedSettings = settings
		capturedApprox = approx
		return twopass.EncodeResult{
			OutputFilename: filepath.Join(dir, "out.mp4"),
			OutputFilesize: 5,
			Commands:       []string{`ffmpeg -i "a b.mp4" out.mp4`},
		}, nil
	})
	h := srv.Handler()

	rec := doReq(h, http.MethodPost, "/encode", baseForm(dir, map[string][]string{
		"startTime": {"10.25"},
		"endTime":   {"40.5"},
		"framerate": {"30"},
		"approx":    {"True"},
		"output":    {`"` + filepath.Join(dir, "out.mp4") + `"`}, // Windows Explorer pasted quotes
	}))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("POST /encode: code=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	srv.Wait()

	if capturedSettings.Start != "10.25" || capturedSettings.End != "40.5" || capturedSettings.Framerate != 30 || !capturedApprox {
		t.Fatalf("unexpected captured settings: %+v approx=%v", capturedSettings, capturedApprox)
	}
	if capturedSettings.Output != filepath.Join(dir, "out.mp4") {
		t.Fatalf("quotes not stripped from output path: %q", capturedSettings.Output)
	}

	page := doReq(h, http.MethodGet, "/", nil).Body.String()
	for _, want := range []string{
		"Your compressed video file (5MB)",
		"as a plain FFmpeg command:",
		`ffmpeg -i &#34;a b.mp4&#34; out.mp4`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("finished page missing %q", want)
		}
	}
}

func TestEncodeValidationAndConflict(t *testing.T) {
	gate := make(chan struct{})
	var calls int
	var mu sync.Mutex
	var dir string
	var srv *Server
	srv, _, dir = makeWebFixture(t, nil, func(_ context.Context, _ *twopass.TwoPass, _ twopass.EncodeSettings, _ bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-gate
		return twopass.EncodeResult{OutputFilename: filepath.Join(dir, "out.mp4"), OutputFilesize: 5}, nil
	})
	h := srv.Handler()

	badCases := []struct {
		name      string
		overrides map[string][]string
		want      string
	}{
		{"blank start", map[string][]string{"startTime": {""}}, "must be numbers of seconds"},
		{"end before start", map[string][]string{"startTime": {"40"}, "endTime": {"10"}}, "Start time must come before the End time"},
		{"end past duration", map[string][]string{"endTime": {"500"}}, "between 0 and 120 seconds"},
		{"target nan", map[string][]string{"target_filesize": {"nan"}}, "File Size must be a number above 0"},
		{"target > input", map[string][]string{"target_filesize": {"60"}}, "larger than the input file"},
		{"bad codec", map[string][]string{"codec": {"bogus"}}, "Pick a Video Codec from the list"},
		{"bad resolution", map[string][]string{"resolution": {"720p"}}, "Resolution must be width x height"},
		{"odd resolution x264", map[string][]string{"resolution": {"1281x720"}}, "x264 needs an even width and height"},
		{"bad crop", map[string][]string{"crop": {"0x0x100"}}, "Crop must be four numbers joined by x"},
		{"crop past edge", map[string][]string{"crop": {"1000x0x1280x720"}}, "goes past the edge of the 1920x1080 video"},
		{"missing output dir", map[string][]string{"output": {filepath.Join(dir, "missing", "out.mp4")}}, "doesn't exist"},
		{"non-int fps", map[string][]string{"framerate": {"29.97"}}, "Frame Rate must be a whole number above 0"},
		{"bad audio br", map[string][]string{"audio_br": {"loud"}}, "Audio Bitrate must be a number above 0"},
		{"no video bitrate left", map[string][]string{"target_filesize": {"0.01"}}, "there is no bitrate left for video"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(h, http.MethodPost, "/encode", baseForm(dir, tc.overrides))
			if rec.Code != http.StatusBadRequest || !strings.Contains(html.UnescapeString(rec.Body.String()), tc.want) {
				t.Fatalf("code=%d, expected 400 containing %q", rec.Code, tc.want)
			}
		})
	}

	// Start a real background encode, then confirm a second POST returns 409 Conflict.
	rec1 := doReq(h, http.MethodPost, "/encode", baseForm(dir, nil))
	if rec1.Code != http.StatusSeeOther {
		t.Fatalf("first encode: code=%d", rec1.Code)
	}
	runningPage := doReq(h, http.MethodGet, "/", nil).Body.String()
	if !strings.Contains(runningPage, "const ENCODING = true;") {
		t.Fatalf("expected ENCODING = true while running")
	}

	rec2 := doReq(h, http.MethodPost, "/encode", baseForm(dir, map[string][]string{"crop": {"0x0x640x360"}}))
	if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "An encode is already running") || !strings.Contains(rec2.Body.String(), `value="0x0x640x360"`) {
		t.Fatalf("expected 409 preserving user input, got code=%d", rec2.Code)
	}

	close(gate)
	srv.Wait()

	if status := doReq(h, http.MethodGet, "/status", nil).Body.String(); strings.TrimSpace(status) != `{"state":"done"}` {
		t.Fatalf("expected done status, got %s", status)
	}
	if calls != 1 {
		t.Fatalf("expected 1 encode call, got %d", calls)
	}
}

func TestMultiTrackAudioLabelsAndValidation(t *testing.T) {
	srv, _, dir := makeWebFixture(t, func(p map[string]any) {
		p["streams"] = append(p["streams"].([]any), map[string]any{
			"codec_type": "audio",
			"bit_rate":   "128000",
			"index":      2,
			"tags":       map[string]any{"title": "Mic"},
		})
	}, nil)
	h := srv.Handler()

	page := doReq(h, http.MethodGet, "/", nil).Body.String()
	if !strings.Contains(page, "1: Mic") {
		t.Fatalf("expected named second audio track '1: Mic' on page")
	}

	// Must check at least one audio stream when include_audio is on.
	rec := doReq(h, http.MethodPost, "/encode", baseForm(dir, nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Check at least one of the Audio Streams") {
		t.Fatalf("expected missing astreams error, got code=%d", rec.Code)
	}

	// Turning off include_audio allows none checked.
	recNoAudio := doReq(h, http.MethodPost, "/encode", baseForm(dir, map[string][]string{"include_audio": nil}))
	if recNoAudio.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 without audio, got %d", recNoAudio.Code)
	}
	srv.Wait()
}

func TestEncodeFailureStates(t *testing.T) {
	errCases := []struct {
		name     string
		err      error
		wantPage string
	}{
		{"setting error", &twopass.SettingError{Msg: "Target file size of 8.00 MiB is too small"}, "Target file size of 8.00 MiB is too small"},
		{"ffmpeg error", &twopass.FFmpegError{PassName: "first", Command: "ffmpeg"}, "Its error message is in the terminal running ff4d"},
		{"unexpected error", errors.New("surprise"), "Something went wrong while encoding"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, dir := makeWebFixture(t, nil, func(_ context.Context, _ *twopass.TwoPass, _ twopass.EncodeSettings, _ bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
				return twopass.EncodeResult{}, tc.err
			})
			h := srv.Handler()
			doReq(h, http.MethodPost, "/encode", baseForm(dir, nil))
			srv.Wait()

			if status := doReq(h, http.MethodGet, "/status", nil).Body.String(); strings.TrimSpace(status) != `{"state":"failed"}` {
				t.Fatalf("expected failed status, got %s", status)
			}
			page := doReq(h, http.MethodGet, "/", nil).Body.String()
			if !strings.Contains(page, tc.wantPage) {
				t.Fatalf("expected %q on failed page", tc.wantPage)
			}
		})
	}
}

func TestProgressSecondsAndJobStatus(t *testing.T) {
	dir := t.TempDir()

	pCases := []struct {
		text string
		want float64
		ok   bool
	}{
		{"out_time_us=1000000\nprogress=continue\nout_time_us=2500000\n", 2.5, true},
		{"out_time_ms=1500000\n", 1.5, true},
		{"out_time_us=N/A\nprogress=continue\n", 0, false},
		{"out_time_us=3000000\r\n", 3, true},
		{"", 0, false},
	}
	for i, tc := range pCases {
		path := filepath.Join(dir, fmt.Sprintf("p%d.txt", i))
		if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		got, ok := ProgressSeconds(path)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("%q: got (%v, %v), want (%v, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}

	// Multi-pass + retry status calculations.
	progress := filepath.Join(dir, "progress.txt")
	if err := os.WriteFile(progress, []byte("out_time_us=15000000\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	job := NewEncodeJob(FormValues{}, 30, "x264", nil, nil)
	job.StartPass("first", progress)
	job.StartPass("second", progress)
	job.StartPass("second", progress) // retry reusing first pass

	st := job.Status()
	if st.Percent == nil || *st.Percent != 75 || st.Label != "Attempt 2, since the last one was over the target. Second pass: 50%" {
		t.Fatalf("unexpected retry status: %+v (pct=%v)", st, st.Percent)
	}

	// VP9 / AV1 first pass without out_time_us shows explanatory message.
	naFile := filepath.Join(dir, "na.txt")
	_ = os.WriteFile(naFile, []byte("out_time_us=N/A\n"), 0o600)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	vp9Job := NewEncodeJob(FormValues{}, 30, "vp9", func() time.Time { return now }, nil)
	vp9Job.StartPass("first", naFile)
	now = now.Add(12400 * time.Millisecond)

	vp9St := vp9Job.Status()
	wantLabel := "First pass: running for 12 s. VP9 doesn't report progress until this pass ends."
	if vp9St.Percent == nil || *vp9St.Percent != 0 || vp9St.Label != wantLabel {
		t.Fatalf("vp9 status: got label=%q pct=%v", vp9St.Label, vp9St.Percent)
	}
}

func TestAmixModesBlankOptionalsAndServerShutdown(t *testing.T) {
	var lastSettings twopass.EncodeSettings
	var dir string
	var srv *Server
	srv, _, dir = makeWebFixture(t, nil, func(_ context.Context, _ *twopass.TwoPass, settings twopass.EncodeSettings, _ bool, _ twopass.PassCallback) (twopass.EncodeResult, error) {
		lastSettings = settings
		return twopass.EncodeResult{OutputFilename: filepath.Join(dir, "out.mp4"), OutputFilesize: 4}, nil
	})
	h := srv.Handler()

	// Blank optional fields keep defaults/source bitrate; mix_normalize turns on both flags.
	rec := doReq(h, http.MethodPost, "/encode", baseForm(dir, map[string][]string{
		"framerate":  {""},
		"audio_br":   {""},
		"resolution": {"50%"},
		"amix_mode":  {"mix_normalize"},
		"astreams":   {"0", "²"}, // non-ASCII digit ignored cleanly
	}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d", rec.Code)
	}
	srv.Wait()
	if lastSettings.Framerate != 0 || lastSettings.AudioBitrate != 0 || !lastSettings.Amix || !lastSettings.AmixNormalize {
		t.Fatalf("unexpected settings: %+v", lastSettings)
	}

	// ListenAndServe shuts down cleanly when context is cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenAndServe(ctx, 0, nil)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListenAndServe returned unexpected error on shutdown: %v", err)
	}
}
