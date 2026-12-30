package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// webTest is a running page for one of the baseline's videos.
type webTest struct {
	*testing.T
	ui     *webUI
	server *httptest.Server
	folder string // where the page's form saves videos
}

func startWeb(t *testing.T, videoName string, s settings) *webTest {
	t.Helper()
	videos, _ := loadBaseline(t)
	folder := t.TempDir()
	path := filepath.Join(folder, "my clip.mp4")
	if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := parseProbe(path, videos[videoName])
	if err != nil {
		t.Fatal(err)
	}
	v.ffmpeg.version = "9.0.1"
	s.output = folder
	if s.targetMiB == 0 {
		s.targetMiB, s.audioKbps, s.codec = 10, 96, "x264"
	}
	ui, err := newWebUI(t.Context(), v, options{settings: s}, make(chan string))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(ui.handler())
	t.Cleanup(server.Close)
	t.Cleanup(ui.encodes.Wait)
	return &webTest{t, ui, server, folder}
}

// form is what a browser would send for the page's starting values, with some of them changed. An empty list removes
// a field, like an unchecked checkbox.
func (w *webTest) form(changes url.Values) url.Values {
	form := url.Values{
		"startTime": {"10"}, "endTime": {"30"}, "target_filesize": {"10"}, "audio_br": {"96"}, "resolution": {""},
		"crop": {""}, "output": {filepath.Join(w.folder, "small.mp4")}, "framerate": {""}, "codec": {"x264"},
		"include_audio": {"True"},
	}
	for name, values := range changes {
		form[name] = values
	}
	return form
}

// get and post return the page's text and its status code. post follows the redirect after a good form.
func (w *webTest) get(path string) (string, int) {
	w.Helper()
	response, err := http.Get(w.server.URL + path)
	return w.read(response, err)
}

func (w *webTest) post(form url.Values) (string, int) {
	w.Helper()
	response, err := http.PostForm(w.server.URL+"/encode", form)
	return w.read(response, err)
}

func (w *webTest) read(response *http.Response, err error) (string, int) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		w.Fatal(err)
	}
	return string(body), response.StatusCode
}

// has fails the test unless the page contains some text. It ignores differences in spacing.
func (w *webTest) has(page, text string) {
	w.Helper()
	if !strings.Contains(strings.Join(strings.Fields(page), " "), text) {
		w.Errorf("the page doesn't have %q", text)
	}
}

func TestPageShowsTheFlags(t *testing.T) {
	w := startWeb(t, "OBS recording, 3 audio tracks", settings{
		targetMiB: 9.5, audioKbps: 64, codec: "vp9", from: "1:00", to: "75%", crop: "0x0x640x480", resolution: "50%",
		frameRate: 30, mixNormalize: true, mix: true, tracks: []int{0, 2}, mono: true,
	})
	page, code := w.get("/")
	if code != http.StatusOK {
		t.Fatalf("got status %d", code)
	}
	for _, want := range []string{
		`max="120" value="60"`, `max="120" value="90"`, `id="target_filesize" type="number" min="0" step="any" value="9.5"`,
		`id="audio_br" type="number" min="0" step="any" value="64"`, `value="0x0x640x480"`, `value="50%"`, `value="30"`,
		`<option selected value="vp9">VP9 (.webm)</option>`, `id="amix_mix_normalize" value="mix_normalize" checked`,
		`id="mono" name="mono" value="True" checked`, `id="astream_0" value="0" checked`, `id="astream_1" value="1" >`, `id="astream_2" value="2" checked`,
		"0: Desktop", "2: Discord", "(3 audio tracks found)", "const ENCODING = false ;",
		`const SOURCE = {"duration":120,"width":1920,"height":1080,"framerate":60,"size_mib":715.2557373046875,"audio_tracks":3,"audio_kbps":96};`,
		`id="progressPanel" hidden>`,
	} {
		w.has(page, want)
	}
	if strings.Contains(page, "ZgotmplZ") { // what html/template writes instead of a value it thinks is unsafe
		t.Error("the template blocked a value")
	}
}

func TestFormFromUnusualFlags(t *testing.T) {
	videos, _ := loadBaseline(t)
	v, err := parseProbe("clip.mp4", videos["game clip, no audio"])
	if err != nil {
		t.Fatal(err)
	}
	values, err := formFromSettings(v, settings{targetMiB: 10, codec: "x264", output: "clips/"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if values.AudioKbps != "" {
		t.Errorf("got audio bitrate %q, want it blank for a video without audio", values.AudioKbps)
	}
	if !endsInSlash(values.Output) {
		t.Errorf("got output %q, want it to keep the slash", values.Output)
	}
}

func TestStreamDetailsKeepTheirOrder(t *testing.T) {
	page, _ := startWeb(t, "OBS recording, 3 audio tracks", settings{}).get("/")
	// Alphabetical order would put height before index
	if !regexp.MustCompile(`index: 0\s+codec_type: video\s+width: 1920\s+height: 1080\s+r_frame_rate: 60/1`).MatchString(page) {
		t.Error("the video stream's details are missing or out of order")
	}
}

func TestPageEscapesWhatItShows(t *testing.T) {
	w := startWeb(t, "game clip", settings{})
	page, code := w.post(w.form(url.Values{"crop": {`"><script>alert(1)</script>`}}))
	if code != http.StatusBadRequest {
		t.Errorf("got status %d, want 400", code)
	}
	if strings.Contains(page, "<script>alert") {
		t.Error("the page ran text from the form as code")
	}
}

func TestVideoSupportsSeeking(t *testing.T) {
	w := startWeb(t, "game clip", settings{})
	request, err := http.NewRequest(http.MethodGet, w.server.URL+"/video", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", "bytes=2-5")
	response, err := http.DefaultClient.Do(request)
	body, code := w.read(response, err)
	if code != http.StatusPartialContent || body != "2345" || response.Header.Get("Content-Type") != "video/mp4" {
		t.Errorf("got %d %q as %s", code, body, response.Header.Get("Content-Type"))
	}
	for _, path := range []string{"/video/", "/my clip.mp4", "/web.html", "/encode"} {
		if _, code := w.get(strings.ReplaceAll(path, " ", "%20")); code == http.StatusOK {
			t.Errorf("%s should not be served", path)
		}
	}
}

func TestOtherWebsitesCannotStartAnEncode(t *testing.T) {
	w := startWeb(t, "game clip", settings{})
	request, err := http.NewRequest(http.MethodPost, w.server.URL+"/encode", strings.NewReader(w.form(nil).Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://example.com")
	response, err := http.DefaultClient.Do(request)
	if _, code := w.read(response, err); code != http.StatusForbidden || w.ui.job != nil {
		t.Errorf("got status %d, want 403 and no encode", code)
	}
}

func TestFormBecomesSettings(t *testing.T) {
	useFakeFFmpeg(t, fakeRun{MiB: 1}, fakeRun{MiB: 1}, fakeRun{MiB: 1}, fakeRun{MiB: 1}, fakeRun{MiB: 1}, fakeRun{MiB: 1}, fakeRun{MiB: 1})
	w := startWeb(t, "OBS recording, 3 audio tracks", settings{})
	for _, test := range []struct {
		name    string
		changes url.Values
		check   func(p *plan) bool
	}{
		{"times keep milliseconds", url.Values{"startTime": {"1.234"}, "astreams": {"0"}},
			func(p *plan) bool { return timestamp(p.clip.start) == "00:00:01.234" }},
		{"tracks", url.Values{"astreams": {"0", "2"}, "amix_mode": {"mix"}},
			func(p *plan) bool { return p.audioFilter == "[0:a:0][0:a:2]amix=inputs=2:normalize=0[a]" }},
		{"normalize", url.Values{"astreams": {"1"}, "amix_mode": {"mix_normalize"}},
			func(p *plan) bool { return p.audioFilter == "[0:a:1]amix=inputs=1:normalize=1[a]" }},
		{"mono", url.Values{"mono": {"True"}, "astreams": {"1"}},
			func(p *plan) bool { return p.settings.mono && strings.HasPrefix(p.audioFilter, "[0:a:1]aresample") }},
		{"no audio", url.Values{"include_audio": {}}, func(p *plan) bool { return !p.hasAudio() }},
		{"blank audio bitrate", url.Values{"audio_br": {""}, "astreams": {"0"}},
			func(p *plan) bool { return p.settings.audioKbps == 0 }},
		{"quoted output path", url.Values{"output": {`"` + filepath.Join(w.folder, "quoted.mp4") + `"`}, "astreams": {"0"}},
			func(p *plan) bool { return filepath.Base(p.output) == "quoted.mp4" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if page, code := w.post(w.form(test.changes)); code != http.StatusOK {
				t.Fatalf("got status %d: %s", code, regexp.MustCompile(`(?s)<ul.*?</ul>`).FindString(page))
			}
			w.ui.encodes.Wait()
			if !test.check(w.ui.job.plan) {
				t.Errorf("unexpected settings %+v", w.ui.job.plan.settings)
			}
		})
	}
}

func TestBadFormsShowEveryProblem(t *testing.T) {
	w := startWeb(t, "OBS recording, 3 audio tracks", settings{})
	for _, test := range []struct {
		changes url.Values
		want    []string
	}{
		{url.Values{"target_filesize": {"big"}, "audio_br": {"-1"}, "framerate": {"29.97"}, "astreams": {}}, []string{
			"The File Size must be a number", "The Audio Bitrate must be a number", "The Frame Rate must be a whole number",
			"Check at least one of the Audio Streams", `value="big"`, `value="29.97"`}},
		{url.Values{"target_filesize": {"NaN"}}, []string{"The File Size must be a number"}},
		// The first two are caught while reading the form, and the rest when it's checked against the video
		{url.Values{"target_filesize": {"-1"}, "framerate": {"fast"}, "startTime": {"30"}, "endTime": {"10"}, "crop": {"0x0x0x0"},
			"resolution": {"720p"}, "output": {filepath.Join(w.folder, "missing", "small.mp4")}, "astreams": {"0"}}, []string{
			"The File Size must be a number", "The Frame Rate must be a whole number", "Time Paradox?", "is empty",
			"Invalid resolution", "doesn&#39;t exist"}},
		{url.Values{"startTime": {"30"}, "endTime": {"10"}, "astreams": {"0"}}, []string{"Time Paradox?"}},
		{url.Values{"target_filesize": {"0.01"}, "astreams": {"0"}}, []string{"no bitrate left for video"}},
		{url.Values{"resolution": {"720p"}, "astreams": {"1"}}, []string{"Invalid resolution", `value="720p"`, `id="astream_1" value="1" checked`}},
		{url.Values{"output": {filepath.Join(w.folder, "missing", "small.mp4")}, "astreams": {"0"}}, []string{"doesn&#39;t exist"}},
		{url.Values{"codec": {"mpeg2"}, "astreams": {"0"}}, []string{"Unknown codec"}},
	} {
		page, code := w.post(w.form(test.changes))
		if code != http.StatusBadRequest || w.ui.job != nil {
			t.Errorf("%v: got status %d, want 400 and no encode", test.changes, code)
		}
		for _, want := range test.want {
			w.has(page, want)
		}
		if strings.Contains(page, "target size (-s) must") {
			t.Errorf("%v: the bad file size is on the list twice", test.changes)
		}
	}
}

func TestEncodeFromThePage(t *testing.T) {
	useFakeFFmpeg(t, fakeRun{MiB: 9})
	w := startWeb(t, "game clip", settings{})
	if status, _ := w.get("/status"); !strings.Contains(status, `"idle"`) {
		t.Errorf("got status %s before any encode", status)
	}
	w.post(w.form(url.Values{"framerate": {"120"}, "verbose": {"True"}}))
	w.ui.encodes.Wait()

	page, _ := w.get("/")
	w.has(page, "Your compressed video (9.00 MiB) is at ")
	w.has(page, "small.mp4")
	w.has(page, "two-pass encoding runs ffmpeg twice")
	w.has(page, "higher than the video&#39;s (60)") // the warning about the frame rate
	w.has(page, `value="120"`)                      // the form keeps what was used
	if status, _ := w.get("/status"); !strings.Contains(status, `"finished"`) {
		t.Errorf("got status %s after the encode", status)
	}
}

func TestOnlyOneEncodeAtATime(t *testing.T) {
	checkCleanup(t)
	useFakeFFmpeg(t, fakeRun{MiB: 1, Hang: true}, fakeRun{MiB: 1})
	w := startWeb(t, "game clip", settings{})
	ctx, stop := context.WithCancel(t.Context())
	w.ui.ctx = ctx
	page, _ := w.post(w.form(nil))
	w.has(page, "const ENCODING = true ;")

	var now jobStatus
	for deadline := time.Now().Add(20 * time.Second); now.Percent <= 50; { // wait until partway through the second pass
		if time.Now().After(deadline) {
			t.Fatalf("still at %+v", now)
		}
		text, _ := w.get("/status")
		if err := json.Unmarshal([]byte(text), &now); err != nil {
			t.Fatal(err)
		}
	}
	if now.Label != "Second pass: 8%" || now.Percent != 53.75 { // 1.5 of 20 seconds
		t.Errorf("got %+v", now)
	}

	page, code := w.post(w.form(url.Values{"crop": {"0x0x100x100"}}))
	if code != http.StatusConflict {
		t.Errorf("got status %d for a second encode, want 409", code)
	}
	w.has(page, "An encode is already running")

	page, code = w.post(w.form(url.Values{"crop": {"0x0"}}))
	if code != http.StatusBadRequest {
		t.Errorf("got status %d for a bad form, want 400", code)
	}
	w.has(page, "Invalid crop")
	w.has(page, "const ENCODING = true ;") // the first encode's progress is still there

	stop() // Ctrl+C
	w.ui.encodes.Wait()
	if left, _ := filepath.Glob(filepath.Join(w.folder, "small*")); len(left) > 0 {
		t.Errorf("left %v behind", left)
	}
}

func TestFailedEncodeOnThePage(t *testing.T) {
	useFakeFFmpeg(t, fakeRun{Fail: true}, fakeRun{MiB: 1})
	w := startWeb(t, "game clip", settings{})
	w.post(w.form(nil))
	w.ui.encodes.Wait()
	page, _ := w.get("/")
	w.has(page, "Its error message is in the terminal running ff4d")

	w.post(w.form(nil)) // a failure doesn't block the next encode
	w.ui.encodes.Wait()
	page, _ = w.get("/")
	w.has(page, "Your compressed video")
}

func TestStatusLabels(t *testing.T) {
	started := time.Now()
	for _, test := range []struct {
		codec    string
		progress progress
		percent  float64
		label    string
	}{
		{"x264", progress{}, 0, "Starting…"},
		{"x264", progress{attempt: 1, pass: "first", started: started}, 0, "First pass: running for 7 s"},
		{"vp9", progress{attempt: 1, pass: "first", started: started}, 0, "First pass: running for 7 s. VP9 doesn't report progress until this pass ends."},
		{"vp9", progress{attempt: 1, pass: "second", started: started}, 50, "Second pass: running for 7 s"},
		{"x264", progress{attempt: 1, pass: "first", started: started, done: 5 * time.Second}, 25, "First pass: 50%"},
		{"x264", progress{attempt: 1, pass: "second", started: started, done: 5 * time.Second}, 75, "Second pass: 50%"},
		{"x264", progress{attempt: 2, pass: "second", started: started, done: 11 * time.Second}, 100, "Attempt 2, since the last one was over the target. Second pass: 100%"},
		{"h264_nvenc", progress{attempt: 1, pass: "single", started: started, done: 5 * time.Second}, 50, "Encoding: 50%"},
	} {
		c, err := findCodec(test.codec)
		if err != nil {
			t.Fatal(err)
		}
		j := &job{plan: &plan{codec: c, clip: clip{end: 10 * time.Second}}, progress: test.progress}
		got := j.status(started.Add(7 * time.Second))
		if want := (jobStatus{"running", test.percent, test.label}); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
}

func TestNewVersionNotice(t *testing.T) {
	w := startWeb(t, "game clip", settings{})
	update := make(chan string, 1)
	w.ui.update = update
	if page, _ := w.get("/"); strings.Contains(page, "New version available") {
		t.Error("the notice is showing without a new version")
	}
	update <- "v9.9.9"
	for range 2 { // it stays after a refresh
		page, _ := w.get("/")
		w.has(page, "New version available: <strong>v9.9.9</strong>")
	}
}

func TestServeWeb(t *testing.T) {
	w := startWeb(t, "game clip", settings{})
	ctx, stop := context.WithCancel(t.Context())
	opened := make(chan string, 1)
	finished := make(chan error, 1)
	go func() { finished <- serveWeb(ctx, w.ui, 0, func(url string) { opened <- url }) }()

	address := <-opened
	if !strings.HasPrefix(address, "http://127.0.0.1:") {
		t.Errorf("opened %s, which other computers might reach", address)
	}
	response, err := http.Get(address)
	if _, code := w.read(response, err); code != http.StatusOK {
		t.Errorf("got status %d", code)
	}

	port := 0
	fmt.Sscanf(address, "http://127.0.0.1:%d", &port)
	if err := serveWeb(ctx, w.ui, port, func(string) {}); err == nil || !strings.Contains(err.Error(), "try another --port") {
		t.Errorf("got error %v for a port that's in use", err)
	}

	stop()
	if err := <-finished; err != nil {
		t.Errorf("got error %v after Ctrl+C", err)
	}
}
