package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zfleeman/ffmpeg4discord/internal/encode"
	"github.com/zfleeman/ffmpeg4discord/internal/version"
)

//go:embed templates/web.html
var templateFS embed.FS

var (
	webTmpl = template.Must(template.ParseFS(templateFS, "templates/web.html"))

	webResolutionRe = regexp.MustCompile(`^(?:\d+x\d+|\d+|\d+(?:\.\d+)?%)$`)
	webCropRe       = regexp.MustCompile(`^\d+x\d+x\d+x\d+$`)
)

// SourceFacts holds input metadata exposed to web.html's client-side JavaScript validator.
type SourceFacts struct {
	Duration    float64  `json:"duration"`
	Width       int      `json:"width"`
	Height      int      `json:"height"`
	Framerate   int      `json:"framerate"`
	SizeMiB     float64  `json:"size_mib"`
	AudioTracks int      `json:"audio_tracks"`
	AudioKbps   *float64 `json:"audio_kbps"`
}

// FormValues holds stringified field values rendered back into web.html.
type FormValues struct {
	StartTime      string
	EndTime        string
	TargetFilesize string
	Approx         bool
	Resolution     string
	Crop           string
	Output         string
	Codec          string
	Framerate      string
	AudioBitrate   string
	IncludeAudio   bool
	AmixMode       string
	AudioStreams   []int
	AudioSet       bool // false means every track is checked
	Verbose        bool
}

// TrackChecked reports whether audio stream checkbox idx should render checked.
func (v FormValues) TrackChecked(idx int) bool {
	if !v.AudioSet {
		return true
	}
	return slices.Contains(v.AudioStreams, idx)
}

type codecOption struct {
	Name  string
	Label string
}

type audioTrackView struct {
	Index int
	Label string
}

type streamField struct {
	Key   string
	Value string
}

type streamDetailView struct {
	Index  int
	Fields []streamField
}

type pageData struct {
	FileURL            string
	Duration           float64
	Source             SourceFacts
	CodecOptions       []codecOption
	AudioTracks        []audioTrackView
	VideoStreamDetails []streamDetailView
	AudioStreamDetails []streamDetailView
	VersionInfo        version.Info
	Values             FormValues
	Encoding           bool
	EncodingJS         template.JS
	AlertHidden        bool
	Message            string
	CommandsText       string
	Errors             []string
}

// SourceFactsFromEncoder extracts input metadata for the Web UI's client-side checks.
func SourceFactsFromEncoder(enc *encode.Encoder) SourceFacts {
	var audioKbps *float64
	if enc.SourceAudioBR > 0 {
		v := enc.SourceAudioBR / 1000
		audioKbps = &v
	}
	return SourceFacts{
		Duration:    enc.Duration,
		Width:       enc.Width,
		Height:      enc.Height,
		Framerate:   enc.InitFramerate,
		SizeMiB:     enc.InputFilesize,
		AudioTracks: len(enc.AudioStreams),
		AudioKbps:   audioKbps,
	}
}

// Server serves the local ffmpeg4discord Web UI and coordinates single-job background encodes.
type Server struct {
	encoder     *encode.Encoder
	defaults    encode.Settings
	approx      bool
	codecs      []string
	source      SourceFacts
	versionInfo version.Info
	runLoop     LoopFunc
	now         func() time.Time
	logger      *log.Logger
	ctx         context.Context

	mu  sync.Mutex
	job *EncodeJob
	wg  sync.WaitGroup
}

// ServerOptions configures optional dependencies for Server.
type ServerOptions struct {
	Codecs  []string
	RunLoop LoopFunc
	Logger  *log.Logger
	Context context.Context
}

// NewServer creates a Web UI handler for enc with initial defaults from CLI flags.
func NewServer(
	enc *encode.Encoder,
	defaults encode.Settings,
	approx bool,
	ver version.Info,
	opts ServerOptions,
) *Server {
	codecs := opts.Codecs
	if len(codecs) == 0 {
		codecs = encode.AvailableCodecs()
	}
	runLoop := opts.RunLoop
	if runLoop == nil {
		runLoop = encode.RunLoop
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.Default()
	}
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	return &Server{
		encoder:     enc,
		defaults:    defaults,
		approx:      approx,
		codecs:      codecs,
		source:      SourceFactsFromEncoder(enc),
		versionInfo: ver,
		runLoop:     runLoop,
		now:         time.Now,
		logger:      logger,
		ctx:         ctx,
	}
}

// Handler returns the http.Handler serving /, /video, /status, and /encode.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /video", s.handleVideo)
	mux.HandleFunc("GET /status", s.handleStatus)
	mux.HandleFunc("POST /encode", s.handleEncode)
	return mux
}

// Wait blocks until any running background encode finishes (used after context cancellation).
func (s *Server) Wait() {
	s.wg.Wait()
}

// Listen binds 127.0.0.1:port atomically, avoiding port-check race conditions.
// If port is 0 (or if a requested port is already taken), the OS picks an available port.
func (s *Server) Listen(port int) (net.Listener, error) {
	if port > 0 {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return ln, nil
		}
		s.logger.Printf("Port %d is already in use. Picking an available port.", port)
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

// Serve serves the Web UI on an already-bound listener until ctx is cancelled, then shuts down cleanly.
func (s *Server) Serve(ctx context.Context, ln net.Listener, openBrowser func(string)) error {
	s.ctx = ctx
	httpSrv := &http.Server{Handler: s.Handler()}
	urlStr := "http://" + ln.Addr().String()

	if openBrowser != nil {
		go func() {
			select {
			case <-time.After(500 * time.Millisecond):
				openBrowser(urlStr)
			case <-ctx.Done():
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Printf("Serving Web UI at %s (press Ctrl+C to stop)", urlStr)
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		// Wait for any active FFmpeg encode goroutine to receive cancellation and remove its temp dir.
		s.Wait()
		return <-errCh
	}
}

// ListenAndServe binds a local port and serves the Web UI until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context, port int, openBrowser func(string)) error {
	ln, err := s.Listen(port)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln, openBrowser)
}

// OpenBrowser launches the system default web browser pointing at rawURL.
func OpenBrowser(rawURL string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	_ = cmd.Start()
}

func (s *Server) handleVideo(w http.ResponseWriter, r *http.Request) {
	// Serve only the single input video file, never exposing sibling files in its directory.
	http.ServeFile(w, r, s.encoder.Filename)
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	job := s.job
	s.mu.Unlock()

	payload := StatusPayload{State: "idle"}
	if job != nil {
		payload = job.Status()
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	job := s.job
	s.mu.Unlock()

	if job == nil {
		values := formValuesFromSettings(s.encoder, s.defaults, s.approx)
		s.renderPage(w, http.StatusOK, pageData{Values: values, AlertHidden: true})
		return
	}

	state, values, res, errs := job.Snapshot()
	switch state {
	case "running":
		s.renderPage(w, http.StatusOK, pageData{Values: values, Encoding: true, AlertHidden: true})
	case "failed":
		s.renderPage(w, http.StatusOK, pageData{Values: values, AlertHidden: true, Errors: errs})
	default:
		s.renderPage(w, http.StatusOK, pageData{
			Values:       values,
			AlertHidden:  false,
			Message:      encode.SuccessMessage(res),
			CommandsText: encode.FormatCommands(res.Commands),
		})
	}
}

func (s *Server) handleEncode(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	if s.job != nil && s.job.IsRunning() {
		s.mu.Unlock()
		values := formValuesFromRequest(s.encoder, s.defaults, s.approx, r.PostForm)
		s.renderPage(w, http.StatusConflict, pageData{
			Values:      values,
			Encoding:    true,
			AlertHidden: true,
			Errors:      []string{"An encode is already running. Wait for it to finish, then try again."},
		})
		return
	}

	formSettings, formErrs := ParseEncodeForm(r.PostForm, s.encoder, s.codecs)
	_, formApprox := r.PostForm["approx"]

	if len(formErrs) == 0 {
		// Pre-check with a dry run so bitrate/crop/resolution errors surface before progress starts.
		if _, err := s.encoder.Run(r.Context(), formSettings, encode.RunOptions{DryRun: true}); err != nil {
			var settingErr *encode.SettingError
			if errors.As(err, &settingErr) {
				formErrs = append(formErrs, settingErr.Error())
			} else {
				formErrs = append(formErrs, err.Error())
			}
		}
	}

	if len(formErrs) > 0 {
		s.mu.Unlock()
		values := formValuesFromRequest(s.encoder, s.defaults, formApprox, r.PostForm)
		s.renderPage(w, http.StatusBadRequest, pageData{
			Values:      values,
			AlertHidden: true,
			Errors:      formErrs,
		})
		return
	}

	start, end, _ := s.encoder.ClipTimes(formSettings)
	values := formValuesFromSettings(s.encoder, formSettings, formApprox)
	job := newEncodeJob(values, end-start, formSettings.Codec, s.now, s.logger)
	s.job = job
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		job.Run(s.ctx, s.runLoop, s.encoder, formSettings, formApprox)
	}()

	// 303 redirect ensures refreshing the progress page does not resubmit the form.
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) renderPage(w http.ResponseWriter, statusCode int, data pageData) {
	data.FileURL = "/video"
	data.Duration = s.encoder.Duration
	data.Source = s.source
	data.VersionInfo = s.versionInfo
	data.CodecOptions = buildCodecOptions(s.codecs)
	data.AudioTracks = buildAudioTrackViews(s.encoder.AudioStreams)
	data.VideoStreamDetails = buildStreamDetails(s.encoder.Probe.Streams, "video")
	data.AudioStreamDetails = buildStreamDetails(s.encoder.Probe.Streams, "audio")
	if data.Encoding {
		data.EncodingJS = template.JS("true")
	} else {
		data.EncodingJS = template.JS("false")
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(statusCode)
	if err := webTmpl.Execute(w, data); err != nil {
		s.logger.Printf("render web.html: %v", err)
	}
}

func buildCodecOptions(codecs []string) []codecOption {
	opts := make([]codecOption, 0, len(codecs))
	for _, name := range codecs {
		label := name
		if profile, ok := encode.LookupCodec(name); ok {
			label = profile.Label
		}
		opts = append(opts, codecOption{Name: name, Label: label})
	}
	return opts
}

func buildAudioTrackViews(streams []encode.ProbeStream) []audioTrackView {
	views := make([]audioTrackView, 0, len(streams))
	for i, stream := range streams {
		label := strconv.Itoa(i)
		if title := stream.Tags["title"]; title != "" {
			label = fmt.Sprintf("%d: %s", i, title)
		}
		views = append(views, audioTrackView{Index: i, Label: label})
	}
	return views
}

func buildStreamDetails(streams []encode.ProbeStream, codecType string) []streamDetailView {
	var details []streamDetailView
	idx := 0
	for _, stream := range streams {
		if stream.CodecType != codecType {
			continue
		}
		keys := make([]string, 0, len(stream.Raw))
		for k := range stream.Raw {
			if k == "disposition" || k == "tags" {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fields := make([]streamField, 0, len(keys))
		for _, k := range keys {
			fields = append(fields, streamField{Key: k, Value: fmt.Sprintf("%v", stream.Raw[k])})
		}
		details = append(details, streamDetailView{Index: idx, Fields: fields})
		idx++
	}
	return details
}

func formValuesFromSettings(enc *encode.Encoder, settings encode.Settings, approx bool) FormValues {
	amixMode := "off"
	if settings.Amix {
		if settings.AmixNormalize {
			amixMode = "mix_normalize"
		} else {
			amixMode = "mix"
		}
	}

	start, end, err := enc.ClipTimes(settings)
	if err != nil {
		start, end = 0, enc.Duration
	}

	outPath := settings.Output
	if outPath == "" {
		outPath = "."
	}
	if abs, err := filepath.Abs(outPath); err == nil {
		outPath = abs
	}

	audioStr := ""
	if settings.AudioBitrate > 0 {
		audioStr = strconv.FormatFloat(settings.AudioBitrate, 'g', -1, 64)
	} else if enc.SourceAudioBR > 0 {
		audioStr = strconv.FormatFloat(enc.SourceAudioBR/1000, 'g', -1, 64)
	}

	fpsStr := ""
	if settings.Framerate > 0 {
		fpsStr = strconv.Itoa(settings.Framerate)
	}

	return FormValues{
		StartTime:      strconv.FormatFloat(start, 'g', -1, 64),
		EndTime:        strconv.FormatFloat(end, 'g', -1, 64),
		TargetFilesize: strconv.FormatFloat(settings.TargetFilesize, 'g', -1, 64),
		Approx:         approx,
		Resolution:     settings.Resolution,
		Crop:           settings.Crop,
		Output:         outPath,
		Codec:          settings.Codec,
		Framerate:      fpsStr,
		AudioBitrate:   audioStr,
		IncludeAudio:   !settings.NoAudio,
		AmixMode:       amixMode,
		AudioStreams:   append([]int(nil), settings.AudioStreams...),
		AudioSet:       settings.AudioStreamsSet,
		Verbose:        settings.Verbose,
	}
}

func formValuesFromRequest(enc *encode.Encoder, defaults encode.Settings, approx bool, form url.Values) FormValues {
	v := formValuesFromSettings(enc, defaults, approx)
	v.StartTime = form.Get("startTime")
	v.EndTime = form.Get("endTime")
	v.TargetFilesize = form.Get("target_filesize")
	v.Resolution = form.Get("resolution")
	v.Crop = form.Get("crop")
	v.Output = form.Get("output")
	v.Codec = form.Get("codec")
	v.Framerate = form.Get("framerate")
	v.AudioBitrate = form.Get("audio_br")

	_, v.Approx = form["approx"]
	_, v.IncludeAudio = form["include_audio"]
	_, v.Verbose = form["verbose"]

	if v.IncludeAudio {
		if mode := form.Get("amix_mode"); mode != "" {
			v.AmixMode = mode
		} else {
			v.AmixMode = "off"
		}
		v.AudioStreams = parseFormAudioStreams(form["astreams"])
		v.AudioSet = true
	}
	return v
}

// ParseEncodeForm validates a submitted Web UI form and builds encode.Settings.
func ParseEncodeForm(form url.Values, enc *encode.Encoder, codecs []string) (encode.Settings, []string) {
	var errs []string

	start, startOK := parseFiniteFloat(form.Get("startTime"))
	end, endOK := parseFiniteFloat(form.Get("endTime"))
	if !startOK || !endOK {
		errs = append(errs, "The Start and End times must be numbers of seconds.")
	} else if start < 0 || !(start < end) || end > enc.Duration {
		errs = append(errs, fmt.Sprintf(
			"The Start time must come before the End time, and both must be between 0 and %g seconds.",
			enc.Duration,
		))
	}

	target, targetOK := parseFiniteFloat(form.Get("target_filesize"))
	if !targetOK || target <= 0 {
		errs = append(errs, "The File Size must be a number above 0.")
	} else if target > enc.InputFilesize {
		errs = append(errs, fmt.Sprintf(
			"The File Size (%g MiB) is larger than the input file (%.2f MiB).",
			target, enc.InputFilesize,
		))
	}

	codec := form.Get("codec")
	if !slices.Contains(codecs, codec) {
		errs = append(errs, "Pick a Video Codec from the list.")
	}

	resolution := strings.TrimSpace(form.Get("resolution"))
	if resolution != "" && !webResolutionRe.MatchString(resolution) {
		errs = append(errs, "The Resolution must be width x height, a height, or a percentage, e.g. 1280x720, 720, or 50%.")
	}

	crop := strings.TrimSpace(form.Get("crop"))
	if crop != "" && !webCropRe.MatchString(crop) {
		errs = append(errs, "The Crop must be four numbers joined by x (x offset, y offset, width, height), e.g. 255x0x1410x1080.")
	}

	// Windows Explorer's "Copy as path" wraps pasted paths in double quotes.
	output := strings.Trim(strings.TrimSpace(form.Get("output")), `"`)
	if output == "" {
		output = "."
	}
	if !isDir(output) && !isDir(filepath.Dir(output)) {
		errs = append(errs, fmt.Sprintf("The output folder %s doesn't exist.", filepath.Dir(output)))
	}

	framerate := 0
	if rawFPS := strings.TrimSpace(form.Get("framerate")); rawFPS != "" {
		n, err := strconv.Atoi(rawFPS)
		if err != nil || n <= 0 {
			errs = append(errs, "The Frame Rate must be a whole number above 0, e.g. 30, or left blank to keep the original.")
		} else {
			framerate = n
		}
	}

	audioKbps := 0.0
	if rawAudio := strings.TrimSpace(form.Get("audio_br")); rawAudio != "" {
		v, ok := parseFiniteFloat(rawAudio)
		if !ok || v <= 0 {
			errs = append(errs, "The Audio Bitrate must be a number above 0.")
		} else {
			audioKbps = v
		}
	}

	_, includeAudio := form["include_audio"]
	astreams := parseFormAudioStreams(form["astreams"])
	if includeAudio && len(enc.AudioStreams) > 1 && len(astreams) == 0 {
		errs = append(errs, "Check at least one of the Audio Streams, or turn off Include Audio.")
	}

	if len(errs) > 0 {
		return encode.Settings{}, errs
	}

	amixMode := form.Get("amix_mode")
	_, verbose := form["verbose"]

	settings := encode.Settings{
		TargetFilesize:  target,
		Output:          output,
		Start:           strconv.FormatFloat(start, 'g', -1, 64),
		End:             strconv.FormatFloat(end, 'g', -1, 64),
		AudioBitrate:    audioKbps,
		Codec:           codec,
		Crop:            crop,
		Resolution:      resolution,
		Framerate:       framerate,
		NoAudio:         !includeAudio,
		Amix:            amixMode == "mix" || amixMode == "mix_normalize",
		AmixNormalize:   amixMode == "mix_normalize",
		AudioStreams:    astreams,
		AudioStreamsSet: len(astreams) > 0,
		Verbose:         verbose,
	}
	return settings, nil
}

func parseFiniteFloat(raw string) (float64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func parseFormAudioStreams(raw []string) []int {
	var streams []int
	for _, s := range raw {
		if isASCIIDecimal(s) {
			if n, err := strconv.Atoi(s); err == nil {
				streams = append(streams, n)
			}
		}
	}
	return streams
}

func isASCIIDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
