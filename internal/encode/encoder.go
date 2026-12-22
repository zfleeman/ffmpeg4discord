package encode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// FileSizeMult converts bytes to mebibytes (MiB = 1,048,576 bytes).
const FileSizeMult = 1.0 / (1024 * 1024)

// MinRetryStep is the minimum fraction by which TargetFilesize shrinks on each retry attempt.
const MinRetryStep = 0.02

var (
	resolutionWxHRe     = regexp.MustCompile(`^(\d+)x(\d+)$`)
	resolutionHeightRe  = regexp.MustCompile(`^(\d+)$`)
	resolutionPercentRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)%$`)
	cropRe              = regexp.MustCompile(`^(\d+)x(\d+)x(\d+)x(\d+)$`)
)

// SettingError represents invalid user-provided encode settings (plain text, safe for CLI or Web UI).
type SettingError struct {
	Msg string
}

func (e *SettingError) Error() string { return e.Msg }

// FFmpegError wraps an FFmpeg process failure with the pass name, formatted command, and optional hint.
type FFmpegError struct {
	PassName string
	Command  string
	Hint     string
	Err      error
}

func (e *FFmpegError) Error() string {
	msg := fmt.Sprintf(
		"FFmpeg failed during the %s pass.\n\n"+
			"Look for FFmpeg's error message printed above -- it names the actual "+
			"problem (an unsupported option, a bad filter, a missing encoder, etc.).\n\n"+
			"The command that failed was:\n%s",
		e.PassName, e.Command,
	)
	if e.Hint != "" {
		msg += "\n\n" + e.Hint
	}
	return msg
}

func (e *FFmpegError) Unwrap() error { return e.Err }

// Settings holds all user choices for a single encode attempt.
type Settings struct {
	TargetFilesize  float64
	Output          string
	Start           string
	End             string
	FilenameTimes   bool
	AudioBitrate    float64 // kbps; 0 means keep the source audio bitrate
	Codec           string
	Crop            string
	Resolution      string
	Framerate       int // 0 means keep the source framerate
	NoAudio         bool
	Amix            bool
	AmixNormalize   bool
	AudioStreams    []int
	AudioStreamsSet bool // distinguishes omitted/all (false) from explicit [] (true)
	Verbose         bool
}

// Result holds the output path, final size in MiB, and user-facing FFmpeg commands.
type Result struct {
	OutputFilename string
	OutputFilesize float64 // in MiB, or 0 for dry runs
	Commands       []string
}

// PassCallback is notified before each pass starts with the pass name ("first", "second", "single")
// and the path to the -progress file FFmpeg will write to.
type PassCallback func(passName, progressFile string)

// RunOptions controls optional behaviors of Encoder.Run.
type RunOptions struct {
	DryRun         bool
	OnPass         PassCallback
	LogDir         string
	ReuseFirstPass bool
}

// Encoder probes a media file once and runs any number of target-size encodes against it.
type Encoder struct {
	Filename      string
	Probe         ProbeData
	Duration      float64
	InputFilesize float64 // in MiB
	Width         int     // post-rotation width as FFmpeg filters see it
	Height        int     // post-rotation height as FFmpeg filters see it
	Ratio         float64
	InitFramerate int
	AudioStreams  []ProbeStream
	VideoStream   *ProbeStream
	SourceAudioBR float64 // first audio track's bitrate in bps, or 0 when no audio
	Tonemap       []FilterSpec

	runner   Runner
	goos     string
	now      func() time.Time
	fileSize func(string) (int64, error)
	stdout   io.Writer
	logger   *log.Logger
}

type encoderOptions struct {
	runner   Runner
	goos     string
	now      func() time.Time
	fileSize func(string) (int64, error)
	stdout   io.Writer
	logger   *log.Logger
}

// New probes filename with the system ffprobe and initializes an Encoder.
func New(ctx context.Context, filename string) (*Encoder, error) {
	return newWithOptions(ctx, filename, encoderOptions{})
}

// NewWithRunner probes filename using a custom Runner (useful for testing callers without FFmpeg).
func NewWithRunner(ctx context.Context, filename string, runner Runner) (*Encoder, error) {
	return newWithOptions(ctx, filename, encoderOptions{runner: runner})
}

func newWithOptions(ctx context.Context, filename string, opts encoderOptions) (*Encoder, error) {
	if opts.runner == nil {
		opts.runner = ExecRunner{}
	}
	if opts.goos == "" {
		opts.goos = runtime.GOOS
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.fileSize == nil {
		opts.fileSize = defaultFileSize
	}
	if opts.stdout == nil {
		opts.stdout = os.Stdout
	}
	if opts.logger == nil {
		opts.logger = log.Default()
	}

	raw, err := opts.runner.Probe(ctx, filename)
	if err != nil {
		return nil, err
	}
	var probe ProbeData
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("parse ffprobe JSON: %w", err)
	}

	enc := &Encoder{
		Filename: filename,
		Probe:    probe,
		runner:   opts.runner,
		goos:     opts.goos,
		now:      opts.now,
		fileSize: opts.fileSize,
		stdout:   opts.stdout,
		logger:   opts.logger,
	}
	if err := enc.processProbe(); err != nil {
		return nil, err
	}
	return enc, nil
}

func defaultFileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (e *Encoder) processProbe() error {
	duration, err := strconv.ParseFloat(e.Probe.Format.Duration, 64)
	if err != nil {
		return fmt.Errorf("parse duration %q: %w", e.Probe.Format.Duration, err)
	}
	sizeBytes, err := strconv.ParseFloat(e.Probe.Format.Size, 64)
	if err != nil {
		return fmt.Errorf("parse size %q: %w", e.Probe.Format.Size, err)
	}
	e.Duration = duration
	e.InputFilesize = sizeBytes * FileSizeMult

	for i := range e.Probe.Streams {
		stream := e.Probe.Streams[i]
		switch stream.CodecType {
		case "video":
			s := stream
			e.VideoStream = &s
			w, h := stream.Width, stream.Height
			rotation := streamRotation(stream)
			// Normalize negative rotations (e.g. -90) so modulo matches a positive remainder.
			if ((rotation%180)+180)%180 == 90 {
				w, h = h, w
			}
			e.Width = w
			e.Height = h
			if h > 0 {
				e.Ratio = float64(w) / float64(h)
			}
			e.InitFramerate = parseFramerate(stream.RFrameRate)
		case "audio":
			e.AudioStreams = append(e.AudioStreams, stream)
		}
	}

	if len(e.AudioStreams) > 0 {
		// MKV files (like OBS recordings) often omit per-stream bit_rate; fall back to 96 kbps.
		br, err := strconv.ParseFloat(e.AudioStreams[0].BitRate, 64)
		if err != nil || br <= 0 {
			e.SourceAudioBR = FallbackAudioBitrate
		} else {
			e.SourceAudioBR = br
		}
	} else {
		e.logger.Print("No audio stream found in the media file.")
	}

	if e.VideoStream != nil && HDRTransfers[e.VideoStream.ColorTransfer] {
		e.Tonemap = TonemapFilters(e.Probe)
		if len(e.Tonemap) == 0 {
			e.logger.Print(
				"This video is HDR, but your ffmpeg can't convert it to SDR. It needs ffmpeg 8.0 " +
					"or newer, or a build with zscale (libzimg). The output may look washed out.",
			)
		}
	}
	return nil
}

func streamRotation(stream ProbeStream) int {
	rotation := 0
	if raw, ok := stream.Tags["rotate"]; ok {
		if v, err := strconv.Atoi(raw); err == nil {
			rotation = v
		}
	}
	for _, sd := range stream.SideDataList {
		if sd.Rotation != nil {
			rotation = *sd.Rotation
		}
	}
	return rotation
}

func parseFramerate(rate string) int {
	parts := strings.SplitN(rate, "/", 2)
	if len(parts) != 2 {
		return 0
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || den == 0 {
		return 0
	}
	return int(math.Round(num / den))
}

// ClipTimes returns the clip start and end times in seconds for settings.
func (e *Encoder) ClipTimes(settings Settings) (float64, float64, error) {
	var start, end float64
	var err error

	if settings.FilenameTimes {
		start, end = e.timesFromFilename()
	} else {
		startStr := settings.Start
		if startStr == "" {
			startStr = "0"
		}
		start, err = ParseTime(startStr, e.Duration)
		if err != nil {
			return 0, 0, err
		}
		if settings.End != "" {
			end, err = ParseTime(settings.End, e.Duration)
			if err != nil {
				return 0, 0, err
			}
		} else {
			end = e.Duration
		}
	}

	if end <= start {
		return 0, 0, &SettingError{
			Msg: fmt.Sprintf(
				"Time Paradox?\n\n"+
					"Something is wrong with your clipping times. Use this\n"+
					"information to further diagnose the problem:\n\n"+
					"- Your video is %s long\n"+
					"- Your clipping times are %s to %s",
				SecondsToTimestamp(e.Duration),
				SecondsToTimestamp(start),
				SecondsToTimestamp(end),
			),
		}
	}
	return start, end, nil
}

func (e *Encoder) timesFromFilename() (float64, float64) {
	fname := filepath.Base(e.Filename)
	if len(fname) < 6 || !isAllDigits(fname[0:6]) {
		e.logger.Print("Warning: Invalid time format in filename. Defaulting to full duration.")
		return 0, e.Duration
	}
	start, err := SecondsFromTSString(fmt.Sprintf("%s:%s:%s", fname[0:2], fname[2:4], fname[4:6]))
	if err != nil {
		e.logger.Print("Warning: Invalid time format in filename. Defaulting to full duration.")
		return 0, e.Duration
	}
	if len(fname) >= 13 && isAllDigits(fname[7:13]) {
		end, err := SecondsFromTSString(fmt.Sprintf("%s:%s:%s", fname[7:9], fname[9:11], fname[11:13]))
		if err == nil {
			return start, end
		}
	}
	return start, e.Duration
}

func isAllDigits(s string) bool {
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

// AudioBitrate returns the target audio bitrate in bits per second.
func (e *Encoder) AudioBitrate(settings Settings) float64 {
	if settings.AudioBitrate > 0 {
		return settings.AudioBitrate * 1000
	}
	return e.SourceAudioBR
}

func (e *Encoder) bitrateTargets(settings Settings, length float64) (bitrateTargets, error) {
	audioBps := e.AudioBitrate(settings)
	audioKbps := 0.0
	if !settings.NoAudio && len(e.AudioStreams) > 0 && audioBps > 0 {
		audioKbps = audioBps / 1000
	}

	br := int64(math.Floor((settings.TargetFilesize*8192)/length-audioKbps)) * 1000
	if br <= 0 {
		return bitrateTargets{}, &SettingError{
			Msg: fmt.Sprintf(
				"Target file size of %.2f MiB is too small for a %g-second clip with %g kbps audio: "+
					"there is no bitrate left for video. Try a larger target size (File Size, or -s), "+
					"a shorter clip, a lower audio bitrate (Audio Bitrate, or -a), or no audio "+
					"(turn off Include Audio, or -an).",
				settings.TargetFilesize, length, audioKbps,
			),
		}
	}

	return bitrateTargets{
		video:   br,
		minrate: int64(math.Round(float64(br) * 0.5)),
		maxrate: int64(math.Round(float64(br) * 1.45)),
		bufsize: br * 2,
	}, nil
}

func (e *Encoder) scaleSize(settings Settings) (int, int, error) {
	res := strings.TrimSpace(settings.Resolution)
	if m := resolutionWxHRe.FindStringSubmatch(res); m != nil {
		w, _ := strconv.Atoi(m[1])
		h, _ := strconv.Atoi(m[2])
		if w > 0 && h > 0 {
			return w, h, nil
		}
	}
	if m := resolutionHeightRe.FindStringSubmatch(res); m != nil {
		h, _ := strconv.Atoi(m[1])
		if h > 0 {
			return -2, h, nil
		}
	}
	if m := resolutionPercentRe.FindStringSubmatch(res); m != nil {
		pct, _ := strconv.ParseFloat(m[1], 64)
		if pct > 0 {
			base := e.Height
			if settings.Crop != "" {
				if cm := cropRe.FindStringSubmatch(settings.Crop); cm != nil {
					base, _ = strconv.Atoi(cm[4])
				}
			}
			// Round to the nearest even height, at least 2 pixels.
			scaled := max(2, int(math.Round(float64(base)*pct/200))*2)
			return -2, scaled, nil
		}
	}
	return 0, 0, &SettingError{
		Msg: fmt.Sprintf(
			"Invalid Resolution (-r) %q. Use width x height, a height, or a percentage of the height, "+
				"e.g. 1280x720, 720, or 50%%.",
			res,
		),
	}
}

func (e *Encoder) checkVideoSize(settings Settings) error {
	var cropW, cropH int
	if settings.Crop != "" {
		m := cropRe.FindStringSubmatch(settings.Crop)
		if m == nil {
			return &SettingError{
				Msg: fmt.Sprintf(
					"Invalid Crop (-x) %q. Use four numbers joined by x (x offset, y offset, width, height), "+
						"e.g. 255x0x1410x1080.",
					settings.Crop,
				),
			}
		}
		x, _ := strconv.Atoi(m[1])
		y, _ := strconv.Atoi(m[2])
		cropW, _ = strconv.Atoi(m[3])
		cropH, _ = strconv.Atoi(m[4])
		if cropW <= 0 || cropH <= 0 {
			return &SettingError{Msg: "The Crop (-x) width and height must be above 0."}
		}
		// FFmpeg quietly shifts out-of-bounds crops instead of failing, so catch it up front.
		if e.Width > 0 && (x+cropW > e.Width || y+cropH > e.Height) {
			return &SettingError{
				Msg: fmt.Sprintf(
					"The Crop (-x) %s goes past the edge of the %dx%d video. "+
						"Keep x offset + width at most %d and y offset + height at most %d.",
					settings.Crop, e.Width, e.Height, e.Width, e.Height,
				),
			}
		}
	}

	var scaleW, scaleH int
	if settings.Resolution != "" {
		var err error
		scaleW, scaleH, err = e.scaleSize(settings)
		if err != nil {
			return err
		}
	}

	// x264 and x265 require even output dimensions.
	if settings.Codec != "x264" && settings.Codec != "x265" {
		return nil
	}
	if settings.Resolution != "" {
		if scaleW%2 != 0 || scaleH%2 != 0 {
			return &SettingError{
				Msg: fmt.Sprintf(
					"%s needs an even width and height, but the Resolution (-r) is %s. "+
						"Use even numbers, e.g. 1280x720 or 720.",
					settings.Codec, settings.Resolution,
				),
			}
		}
	} else if settings.Crop != "" && (cropW%2 != 0 || cropH%2 != 0) {
		return &SettingError{
			Msg: fmt.Sprintf(
				"%s needs an even width and height, but the Crop (-x) is %dx%d. "+
					"Use an even crop width and height, or set an even Resolution (-r).",
				settings.Codec, cropW, cropH,
			),
		}
	}
	return nil
}

func (e *Encoder) checkAudioTracks(settings Settings) error {
	if settings.NoAudio || !settings.AudioStreamsSet || len(settings.AudioStreams) == 0 {
		return nil
	}
	count := len(e.AudioStreams)
	for _, idx := range settings.AudioStreams {
		if idx < 0 || idx >= count {
			var tracks string
			switch count {
			case 0:
				tracks = "This file has no audio tracks."
			case 1:
				tracks = "This file has 1 audio track, numbered 0."
			default:
				tracks = fmt.Sprintf("This file has %d audio tracks, numbered 0 to %d.", count, count-1)
			}
			return &SettingError{Msg: fmt.Sprintf("Audio track %d doesn't exist. %s", idx, tracks)}
		}
	}
	return nil
}

func (e *Encoder) outputFilename(settings Settings) (string, error) {
	ext := ".mp4"
	if strings.Contains(settings.Codec, "vp9") {
		ext = ".webm"
	}

	out := settings.Output
	if out == "" {
		out = "."
	}
	absOut, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}

	if info, err := os.Stat(absOut); err == nil && info.IsDir() {
		base := filepath.Base(e.Filename)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		stem = strings.ReplaceAll(stem, " ", "_")
		stamp := e.now().Format("20060102150405")
		name := fmt.Sprintf("small_%s_%s_%s%s", stem, settings.Codec, stamp, ext)
		return filepath.Join(absOut, name), nil
	}

	currentExt := filepath.Ext(absOut)
	if currentExt != ext {
		e.logger.Printf(
			"You specified %s, but your output file name ends with %s. I've corrected this.",
			settings.Codec, currentExt,
		)
		absOut = strings.TrimSuffix(absOut, currentExt) + ext
	}
	return absOut, nil
}

func (e *Encoder) buildVideoFilters(settings Settings) ([]string, error) {
	var filters []string
	ratio := e.Ratio

	if settings.Crop != "" {
		m := cropRe.FindStringSubmatch(settings.Crop)
		x, y, w, h := m[1], m[2], m[3], m[4]
		filters = append(filters, fmt.Sprintf("crop=w=%s:h=%s:x=%s:y=%s", w, h, x, y))
		wf, _ := strconv.ParseFloat(w, 64)
		hf, _ := strconv.ParseFloat(h, 64)
		if hf > 0 {
			ratio = wf / hf
		}
	}

	if settings.Resolution != "" {
		w, h, err := e.scaleSize(settings)
		if err != nil {
			return nil, err
		}
		filters = append(filters, fmt.Sprintf("scale=%d:%d", w, h))
		if w != -2 && math.Abs(ratio-float64(w)/float64(h)) > 1e-9 {
			e.logger.Print(
				"Your output resolution's aspect ratio does not match the " +
					"input resolution's or your cropped resolution's aspect ratio.",
			)
		}
	}

	// Tone map last so scaling down first means fewer pixels to convert.
	for _, f := range e.Tonemap {
		filters = append(filters, f.String())
	}
	return filters, nil
}

func (e *Encoder) buildAudioSelection(settings Settings) (audioMap, audioFilter string) {
	if settings.NoAudio || len(e.AudioStreams) == 0 {
		return "", ""
	}

	var selected []int
	if !settings.AudioStreamsSet {
		selected = make([]int, len(e.AudioStreams))
		for i := range e.AudioStreams {
			selected[i] = i
		}
	} else {
		selected = settings.AudioStreams
	}
	if len(selected) == 0 {
		return "", ""
	}

	// Without mixing, keep only the first selected stream so audio stays within the bitrate budget.
	if !settings.Amix {
		return fmt.Sprintf("0:a:%d", selected[0]), ""
	}

	var inputs strings.Builder
	for _, idx := range selected {
		fmt.Fprintf(&inputs, "[0:a:%d]", idx)
	}
	normalize := 0
	if settings.AmixNormalize {
		normalize = 1
	}
	filter := fmt.Sprintf("%samix=inputs=%d:normalize=%d[aout]", inputs.String(), len(selected), normalize)
	return "[aout]", filter
}

// Run validates settings, builds FFmpeg commands, and runs one encode attempt (or returns commands for DryRun).
func (e *Encoder) Run(ctx context.Context, settings Settings, opts RunOptions) (Result, error) {
	if settings.Codec == "" {
		settings.Codec = "x264"
	}

	if settings.TargetFilesize > e.InputFilesize {
		return Result{}, &SettingError{
			Msg: fmt.Sprintf(
				"Your target file size is larger than the input file.\n"+
					"Input file size (in MiB):\t%.2f MiB\n"+
					"Target file size (in MiB):\t%.2f MiB\n"+
					"Note: File size is calculated in MiB (1 MiB = 1,048,576 bytes). "+
					"macOS Finder uses MB (1 MB = 1,000,000 bytes), which may differ.",
				e.InputFilesize, settings.TargetFilesize,
			),
		}
	}

	start, end, err := e.ClipTimes(settings)
	if err != nil {
		return Result{}, err
	}
	if err := e.checkVideoSize(settings); err != nil {
		return Result{}, err
	}
	if err := e.checkAudioTracks(settings); err != nil {
		return Result{}, err
	}

	outputFile, err := e.outputFilename(settings)
	if err != nil {
		return Result{}, err
	}

	bitrate, err := e.bitrateTargets(settings, end-start)
	if err != nil {
		return Result{}, err
	}

	videoFilters, err := e.buildVideoFilters(settings)
	if err != nil {
		return Result{}, err
	}
	audioMap, audioFilter := e.buildAudioSelection(settings)

	profile, ok := LookupCodec(settings.Codec)
	if !ok {
		profile = CodecProfile{Name: settings.Codec, Encoder: settings.Codec}
	}

	outFramerate := 0
	if settings.Framerate > 0 {
		if settings.Framerate < e.InitFramerate {
			outFramerate = settings.Framerate
		} else {
			e.logger.Printf(
				"Desired framerate (%d) is more than original framerate (%d). Keeping the original framerate...",
				settings.Framerate, e.InitFramerate,
			)
		}
	}

	major, hasMajor := FFmpegMajorVersion(e.Probe)
	base := passBuildInput{
		inputFile:    e.Filename,
		outputFile:   outputFile,
		startTS:      SecondsToTimestamp(start),
		endTS:        SecondsToTimestamp(end),
		codec:        profile,
		codecName:    settings.Codec,
		fpsFlag:      FPSModeFlag(e.Probe),
		ffmpegMajor:  major,
		hasMajor:     hasMajor,
		framerate:    outFramerate,
		tonemap:      e.Tonemap,
		videoFilters: videoFilters,
		audioMap:     audioMap,
		audioFilter:  audioFilter,
		audioBitrate: e.AudioBitrate(settings),
		bitrate:      bitrate,
		goos:         e.goos,
	}

	// Display commands omit logging flags and the temporary stats directory so users can copy-paste them.
	var commands []string
	if !profile.Hardware {
		commands = append(commands, commandForDisplayOS(buildPass1Args(base), e.goos))
	}
	commands = append(commands, commandForDisplayOS(buildPass2Args(base), e.goos))

	if opts.DryRun {
		return Result{OutputFilename: outputFile, OutputFilesize: 0, Commands: commands}, nil
	}

	logDir := opts.LogDir
	if logDir == "" {
		dir, err := os.MkdirTemp("", "ff4d-*")
		if err != nil {
			return Result{}, fmt.Errorf("create temp stats directory: %w", err)
		}
		defer os.RemoveAll(dir)
		logDir = dir
	}

	loglevel := "error"
	if settings.Verbose {
		loglevel = "verbose"
	}

	hint := ""
	if profile.Hardware {
		hint = fmt.Sprintf(
			"%s is a hardware encoder and needs matching hardware and drivers. "+
				"If yours doesn't have it, try a software codec like x264 (-c x264).",
			settings.Codec,
		)
		if profile.VAAPI {
			hint += " VA-API also needs a driver that can encode this codec; `vainfo` lists the ones yours can."
		}
	}

	execBase := base
	execBase.logDir = logDir
	execBase.includeLogging = true
	execBase.loglevel = loglevel

	if !profile.Hardware {
		if opts.ReuseFirstPass {
			fmt.Fprintln(e.stdout, "Reusing the first pass's stats")
		} else {
			fmt.Fprintln(e.stdout, "Performing first pass")
			pass1In := execBase
			if opts.OnPass != nil {
				progressFile := filepath.Join(logDir, "first-progress.txt")
				_ = os.Remove(progressFile)
				pass1In.progressFile = progressFile
				opts.OnPass("first", progressFile)
			}
			args := buildPass1Args(pass1In)
			if err := e.runner.RunFFmpeg(ctx, args); err != nil {
				if ctx.Err() != nil {
					return Result{}, ctx.Err()
				}
				return Result{}, &FFmpegError{
					PassName: "first",
					Command:  commandForDisplayOS(args, e.goos),
					Err:      err,
				}
			}
		}
	}

	passName := "second"
	if profile.Hardware {
		passName = "single"
		fmt.Fprintln(e.stdout, "Performing single pass (hardware encoder)")
	} else {
		fmt.Fprintln(e.stdout, "\nPerforming second pass")
	}

	pass2In := execBase
	pass2In.overwrite = true
	if opts.OnPass != nil {
		progressFile := filepath.Join(logDir, passName+"-progress.txt")
		// Remove stale progress from a previous retry attempt before FFmpeg starts writing.
		_ = os.Remove(progressFile)
		pass2In.progressFile = progressFile
		opts.OnPass(passName, progressFile)
	}
	args := buildPass2Args(pass2In)
	if err := e.runner.RunFFmpeg(ctx, args); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, &FFmpegError{
			PassName: passName,
			Command:  commandForDisplayOS(args, e.goos),
			Hint:     hint,
			Err:      err,
		}
	}

	bytesWritten, err := e.fileSize(outputFile)
	if err != nil {
		return Result{}, fmt.Errorf("stat encoded output %s: %w", outputFile, err)
	}
	return Result{
		OutputFilename: outputFile,
		OutputFilesize: float64(bytesWritten) * FileSizeMult,
		Commands:       commands,
	}, nil
}

// RunLoop encodes with settings and retries at progressively lower bitrates until the output fits under target.
// Retries reuse the first attempt's two-pass stats because only the target bitrate changes.
func RunLoop(
	ctx context.Context,
	enc *Encoder,
	settings Settings,
	approx bool,
	onPass PassCallback,
) (Result, error) {
	targetFilesize := settings.TargetFilesize

	logDir, err := os.MkdirTemp("", "ff4d-*")
	if err != nil {
		return Result{}, fmt.Errorf("create temp stats directory: %w", err)
	}
	defer os.RemoveAll(logDir)

	attempt := 1
	for {
		result, err := enc.Run(ctx, settings, RunOptions{
			OnPass:         onPass,
			LogDir:         logDir,
			ReuseFirstPass: attempt > 1,
		})
		if err != nil {
			return Result{}, err
		}

		if result.OutputFilesize < targetFilesize || approx {
			return result, nil
		}

		fmt.Fprintf(
			enc.stdout,
			"The output file size (%.2fMB) is still above the target of %gMB.\nRestarting...\n",
			result.OutputFilesize, targetFilesize,
		)
		_ = os.Remove(result.OutputFilename)

		// Scale down by overshoot, always dropping at least MinRetryStep so near-misses don't repeat.
		ratio := math.Min(targetFilesize/result.OutputFilesize, 1-MinRetryStep)
		settings.TargetFilesize = math.Max(settings.TargetFilesize*ratio, 0.1)
		attempt++
	}
}
