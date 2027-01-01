package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// webPage is web.html, built into the program so there's only one file to install.
//
//go:embed web.html
var webPage string

var webTemplate = template.Must(template.New("web.html").Parse(webPage))

// webUI is the web page for one video.
type webUI struct {
	ctx      context.Context // ends on Ctrl+C, which stops the encode
	video    *video
	defaults formValues // what the form starts with, from the flags
	update   <-chan string

	encodes sync.WaitGroup // lets serveWeb wait for a stopped encode to clean up

	mu         sync.Mutex // guards everything below, since each request runs at the same time as the others
	job        *job       // the current or last encode, or nil before the first one
	newVersion string
}

// job is an encode started from the page. It keeps running if the user closes the tab.
type job struct {
	values   formValues // the submitted form, to show again
	plan     *plan
	progress progress
	result   *result // set when it's done
	err      error   // set when it failed
}

func (j *job) running() bool { return j != nil && j.result == nil && j.err == nil }

// newWebUI prepares the page. It returns an error if the flags have a bad start or end time, since the form can't
// show those.
func newWebUI(ctx context.Context, v *video, o options, update <-chan string) (*webUI, error) {
	defaults, err := formFromSettings(v, o.settings, o.approx)
	if err != nil {
		return nil, err
	}
	return &webUI{ctx: ctx, video: v, defaults: defaults, update: update}, nil
}

// serveWeb runs the page until ctx ends.
func serveWeb(ctx context.Context, ui *webUI, port int, openBrowser func(url string)) error {
	// 127.0.0.1 only accepts connections from this computer. The form can write files anywhere, so keep it that way.
	// Port 0 picks a free one.
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("couldn't use port %d, so try another --port or leave it out: %w", port, err)
	}
	server := &http.Server{Handler: ui.handler()}
	context.AfterFunc(ctx, func() { server.Close() })

	url := "http://" + listener.Addr().String()
	status("ff4d is at %s\nPress Ctrl+C here when you're done.", url)
	openBrowser(url)

	err = server.Serve(listener) // returns when the server closes
	ui.encodes.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// openInBrowser opens a page in the default browser. It's fine if that fails, because the address is in the terminal.
func openInBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

func (ui *webUI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", ui.showPage) // {$} matches only "/", not every path under it
	mux.HandleFunc("GET /video", ui.sendVideo)
	mux.HandleFunc("GET /status", ui.sendStatus)
	mux.HandleFunc("POST /encode", ui.startEncode)
	// Without this, any website open in the same browser could submit the form and make ff4d write files
	return http.NewCrossOriginProtection().Handler(mux)
}

// sendVideo sends only the input video. ServeFile lets the browser ask for parts of it, which is how seeking works.
func (ui *webUI) sendVideo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache") // the next run may have another video at the same address
	http.ServeFile(w, r, ui.video.path)
}

// showPage shows the form, plus the current or last encode, so closing the tab and coming back loses nothing.
func (ui *webUI) showPage(w http.ResponseWriter, r *http.Request) {
	ui.mu.Lock()
	page := pageData{Values: ui.defaults}
	if ui.job != nil {
		page = pageData{Values: ui.job.values, Encoding: ui.job.running(), Warnings: ui.job.plan.warnings}
		if ui.job.err != nil {
			page.Errors = []string{errorForPage(ui.job.err)}
		}
		if done := ui.job.result; done != nil {
			page.Result = &pageResult{
				Path: done.path, SizeMiB: done.sizeMiB,
				CommandsTitle: commandsTitle(len(done.commands)), Commands: strings.Join(done.commands, "\n\n"),
			}
		}
	}
	ui.mu.Unlock()
	ui.render(w, http.StatusOK, page)
}

// startEncode checks the form and starts an encode in the background.
func (ui *webUI) startEncode(w http.ResponseWriter, r *http.Request) {
	values, err := readForm(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !values.Audio {
		// The page doesn't send the audio options while audio is off, so show the ones it started with
		values.MixMode = ui.defaults.MixMode
		values.Tracks = ui.defaults.Tracks
		values.Mono = ui.defaults.Mono
	}
	s, problems := values.settings(ui.video)
	p, err := newPlan(ui.video, s)
	if err != nil {
		for _, problem := range splitErrors(err) {
			problems = append(problems, errorForPage(problem))
		}
	}

	ui.mu.Lock()
	running := ui.job.running()
	if len(problems) > 0 {
		ui.mu.Unlock()
		// Another tab can have an encode going, so keep showing its progress
		ui.render(w, http.StatusBadRequest, pageData{Values: values, Encoding: running, Errors: problems})
		return
	}
	if running {
		ui.mu.Unlock()
		ui.render(w, http.StatusConflict, pageData{Values: values, Encoding: true,
			Errors: []string{"An encode is already running. Wait for it to finish, then try again."}})
		return
	}
	j := &job{values: values, plan: p}
	ui.job = j
	ui.mu.Unlock()

	ui.encodes.Go(func() { ui.run(j, values.Approx) })
	// Send the browser to the page that shows the progress. A refresh there doesn't submit the form again.
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// run does the encode and saves how it went.
func (ui *webUI) run(j *job, approx bool) {
	for _, warning := range j.plan.warnings {
		status("%s %s", colored(yellow, "Warning:"), warning)
	}
	done, err := encode(ui.ctx, j.plan, approx, func(now progress) {
		printProgress(now, j.plan.settings.targetMiB)
		ui.mu.Lock()
		defer ui.mu.Unlock()
		j.progress = now
	})
	switch {
	case errors.Is(err, context.Canceled):
	case err != nil:
		status("%s %v", colored(red, "Error:"), err)
	default:
		status("Saved a %.2f MiB video to:\n%s", done.sizeMiB, done.path)
	}

	ui.mu.Lock()
	defer ui.mu.Unlock()
	j.result, j.err = done, err
}

// errorForPage words an error for the page. The details of an ffmpeg failure only make sense in the terminal.
func errorForPage(err error) string {
	if _, failed := errors.AsType[*ffmpegError](err); failed {
		return "ffmpeg failed while encoding. Its error message is in the terminal running ff4d."
	}
	text := err.Error()
	return strings.ToUpper(text[:1]) + text[1:] // Go's errors start with a small letter
}

// jobStatus is what the page's JavaScript gets from /status.
type jobStatus struct {
	State   string  `json:"state"` // "idle", "running", or "finished"
	Percent float64 `json:"percent"`
	Label   string  `json:"label"`
}

func (ui *webUI) sendStatus(w http.ResponseWriter, r *http.Request) {
	ui.mu.Lock()
	now := jobStatus{State: "idle"}
	if ui.job != nil {
		now = ui.job.status(time.Now())
	}
	ui.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(now)
}

// status describes the encode's progress. The percentage covers both passes, with half of the bar for each.
func (j *job) status(now time.Time) jobStatus {
	if !j.running() {
		return jobStatus{State: "finished"}
	}
	name, start, share := "Encoding", 0.0, 100.0
	switch j.progress.pass {
	case "":
		return jobStatus{State: "running", Label: "Starting…"}
	case "first":
		name, start, share = "First pass", 0, 50
	case "second":
		name, start, share = "Second pass", 50, 50
	}

	done := min(j.progress.done.Seconds()/j.plan.clip.length().Seconds(), 1)
	label := fmt.Sprintf("%s: %.0f%%", name, done*100)
	if j.progress.done == 0 {
		label = fmt.Sprintf("%s: running for %.0f s", name, now.Sub(j.progress.started).Seconds())
		if codec := j.plan.codec; j.progress.pass == "first" && codec.quietFirstPass {
			label += fmt.Sprintf(". %s doesn't report progress until this pass ends.", codec.label)
		}
	}
	if j.progress.attempt > 1 {
		label = fmt.Sprintf("Attempt %d, since the last one was over the target. %s", j.progress.attempt, label)
	}
	return jobStatus{State: "running", Percent: start + share*done, Label: label}
}

// formValues is what the form's fields show. The numbers are text, so a typo can be shown again for the user to fix.
type formValues struct {
	Start, End string // in seconds
	Target     string
	Resolution string
	Crop       string
	Output     string
	Codec      string
	FrameRate  string
	AudioKbps  string
	Approx     bool
	Audio      bool
	Mono       bool
	Verbose    bool
	MixMode    string       // "off", "mix", or "mix_normalize"
	Tracks     map[int]bool // which tracks are checked
}

// formFromSettings fills in the form from the command line's settings.
func formFromSettings(v *video, s settings, approx bool) (formValues, error) {
	clip, err := s.clip(v)
	if err != nil {
		return formValues{}, err
	}
	output, err := filepath.Abs(s.output)
	if err != nil {
		return formValues{}, err
	}
	if endsInSlash(s.output) && !endsInSlash(output) {
		output += string(filepath.Separator) // keep the slash, so newPlan can tell that it's meant to be a folder
	}
	values := formValues{
		Start: numberText(clip.start.Seconds()), End: numberText(clip.end.Seconds()), Target: numberText(s.targetMiB),
		Resolution: s.resolution, Crop: s.crop, Output: output, Codec: s.codec,
		AudioKbps: numberText(s.audioKbps), Approx: approx, Audio: !s.noAudio, Mono: s.mono, Verbose: s.verbose,
		MixMode: "off", Tracks: map[int]bool{},
	}
	if s.audioKbps == 0 && len(v.audio) == 0 {
		values.AudioKbps = "" // the form doesn't accept 0
	} else if s.audioKbps == 0 {
		values.AudioKbps = numberText(v.sourceAudioKbps())
	}
	if s.frameRate > 0 {
		values.FrameRate = strconv.Itoa(s.frameRate)
	}
	if s.mixNormalize {
		values.MixMode = "mix_normalize"
	} else if s.mix {
		values.MixMode = "mix"
	}
	for i := range v.audio {
		values.Tracks[i] = len(s.tracks) == 0
	}
	for _, track := range s.tracks {
		values.Tracks[track] = true
	}
	return values, nil
}

// numberText writes a number without trailing zeros, e.g. "20" or "9.5".
func numberText(number float64) string {
	return strconv.FormatFloat(number, 'f', -1, 64)
}

// readForm reads the submitted form.
func readForm(r *http.Request) (formValues, error) {
	if err := r.ParseForm(); err != nil {
		return formValues{}, err
	}
	text := func(name string) string { return strings.TrimSpace(r.PostForm.Get(name)) }
	values := formValues{
		Start: text("startTime"), End: text("endTime"), Target: text("target_filesize"), Resolution: text("resolution"),
		Crop: text("crop"), Codec: text("codec"), FrameRate: text("framerate"), AudioKbps: text("audio_br"),
		Output: strings.Trim(text("output"), `"`), // Windows Explorer's "Copy as path" adds quotes
		// A browser only sends a checkbox when it's checked
		Approx: r.PostForm.Has("approx"), Audio: r.PostForm.Has("include_audio"), Mono: r.PostForm.Has("mono"),
		Verbose: r.PostForm.Has("verbose"),
		MixMode: r.PostForm.Get("amix_mode"),
		Tracks:  map[int]bool{},
	}
	if values.MixMode == "" { // the page leaves this out when audio is off, or when there's only one track
		values.MixMode = "off"
	}
	for _, track := range r.PostForm["astreams"] {
		if number, err := strconv.Atoi(track); err == nil {
			values.Tracks[number] = true
		}
	}
	return values, nil
}

// settings turns the form into the settings for newPlan. It returns the problems that newPlan can't see, like letters
// where a number belongs. A bad number is replaced with standIn, so newPlan can check the rest without repeating it.
func (f formValues) settings(v *video) (settings, []string) {
	var problems []string
	number := func(name, text string, standIn float64) float64 {
		value, err := parseNumber(text)
		if err != nil || value <= 0 {
			problems = append(problems, fmt.Sprintf("The %s must be a number above 0.", name))
			return standIn
		}
		return value
	}
	s := settings{
		targetMiB: number("File Size", f.Target, v.sizeMiB), from: f.Start, to: f.End, output: f.Output, codec: f.Codec,
		crop: f.Crop, resolution: f.Resolution,
		noAudio: !f.Audio, mix: f.MixMode != "off", mixNormalize: f.MixMode == "mix_normalize", mono: f.Mono, verbose: f.Verbose,
	}
	if f.AudioKbps != "" { // blank means the video's own bitrate
		s.audioKbps = number("Audio Bitrate", f.AudioKbps, 1)
	}
	if f.FrameRate != "" {
		var err error
		if s.frameRate, err = strconv.Atoi(f.FrameRate); err != nil || s.frameRate <= 0 {
			problems = append(problems, "The Frame Rate must be a whole number above 0, e.g. 30, or blank to keep the original.")
			s.frameRate = 0
		}
	}
	// The page only has a checkbox for each track when there's more than one
	if f.Audio && len(v.audio) > 1 {
		for i := range v.audio {
			if f.Tracks[i] {
				s.tracks = append(s.tracks, i)
			}
		}
		if len(s.tracks) == 0 { // to newPlan, an empty list would mean every track
			problems = append(problems, "Check at least one of the Audio Streams, or turn off Include Audio.")
		}
	}
	return s, problems
}

// pageData is everything web.html can show.
type pageData struct {
	Values   formValues
	Encoding bool
	Errors   []string
	Warnings []string
	Result   *pageResult

	// render fills in the rest
	Version, NewVersion        string
	UpdateCommand              string // "" when ff4d didn't come from Homebrew or winget
	Source                     sourceFacts
	Codecs                     []codecChoice
	Audio                      []audioTrack
	VideoDetails, AudioDetails []streamDetails
}

type pageResult struct {
	Path                    string
	SizeMiB                 float64
	CommandsTitle, Commands string
}

type codecChoice struct {
	Name, Label string
}

// sourceFacts is what the page's JavaScript checks the form against.
type sourceFacts struct {
	Duration    float64 `json:"duration"` // in seconds
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	FrameRate   int     `json:"framerate"`
	SizeMiB     float64 `json:"size_mib"`
	AudioTracks int     `json:"audio_tracks"`
	AudioKbps   float64 `json:"audio_kbps"`
}

// render fills in the parts of the page that are always the same, and sends it.
func (ui *webUI) render(w http.ResponseWriter, code int, page pageData) {
	v := ui.video
	page.Version, page.NewVersion, page.UpdateCommand = currentVersion(), ui.latestVersion(), updateCommand()
	page.Audio = v.audio
	page.Source = sourceFacts{
		Duration: v.duration.Seconds(), Width: v.width, Height: v.height, FrameRate: v.fps, SizeMiB: v.sizeMiB,
		AudioTracks: len(v.audio), AudioKbps: v.sourceAudioKbps(),
	}
	for _, c := range codecs {
		if c.available() {
			page.Codecs = append(page.Codecs, codecChoice{c.name, fmt.Sprintf("%s (%s)", c.label, c.extension)})
		}
	}
	for _, stream := range v.details {
		switch stream.Kind {
		case "video":
			page.VideoDetails = append(page.VideoDetails, stream)
		case "audio":
			page.AudioDetails = append(page.AudioDetails, stream)
		}
	}

	// Build the whole page before sending any of it, so a mistake in the template can't send half a page
	var html bytes.Buffer
	if err := webTemplate.Execute(&html, page); err != nil {
		status("%s %v", colored(red, "Error:"), err)
		http.Error(w, "ff4d couldn't build this page. The details are in the terminal.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	html.WriteTo(w)
}

// latestVersion returns a newer release's version once the background check finds one.
func (ui *webUI) latestVersion() string {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	select {
	case ui.newVersion = <-ui.update:
	default:
	}
	return ui.newVersion
}
