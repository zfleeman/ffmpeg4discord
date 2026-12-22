package twopass

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Runner abstracts invoking ffprobe and ffmpeg so unit tests can inspect exact arguments without running them.
type Runner interface {
	Probe(ctx context.Context, filename string) ([]byte, error)
	RunFFmpeg(ctx context.Context, args []string) error
}

// ExecRunner invokes the system ffprobe and ffmpeg binaries directly via os/exec (no shell).
type ExecRunner struct {
	Stderr io.Writer
}

// Probe runs ffprobe with JSON output including format, streams, and program version.
func (r ExecRunner) Probe(ctx context.Context, filename string) ([]byte, error) {
	cmd := exec.CommandContext(
		ctx,
		"ffprobe",
		"-show_format",
		"-show_streams",
		"-show_program_version",
		"-of", "json",
		filename,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		// ffprobe's last stderr line names the file and the reason (e.g. "No such file or directory").
		reason := lastNonEmptyLine(stderr.String())
		if reason == "" {
			reason = fmt.Sprintf("ffprobe couldn't read %s", filename)
		}
		return nil, fmt.Errorf("%s: %w", reason, err)
	}
	return stdout.Bytes(), nil
}

// RunFFmpeg executes ffmpeg with args, streaming stderr to the terminal so users see live stats and errors.
func (r ExecRunner) RunFFmpeg(ctx context.Context, args []string) error {
	stderr := r.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = stderr
	return cmd.Run()
}

func lastNonEmptyLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return line
		}
	}
	return ""
}

// Red wraps a terminal message in ANSI red after trimming leading/trailing blank lines.
func Red(text string) string {
	return "\033[31m" + strings.TrimSpace(text) + "\033[0m"
}

// FormatCommands formats the copy-pasteable FFmpeg commands shown to the user after an encode or dry run.
func FormatCommands(commands []string) string {
	header := "Here's what this encode looks like as plain FFmpeg commands (a two-pass encode runs FFmpeg twice):"
	if len(commands) == 1 {
		header = "Here's what this encode looks like as a plain FFmpeg command:"
	}
	parts := append([]string{header}, commands...)
	return strings.Join(parts, "\n\n")
}

// CommandForDisplay quotes an ffmpeg argument list so the user can paste it straight into their terminal.
func CommandForDisplay(args []string) string {
	return CommandForDisplayOS(args, runtime.GOOS)
}

// CommandForDisplayOS formats args with POSIX single-quoting on Unix or double-quoting on Windows.
func CommandForDisplayOS(args []string, goos string) string {
	full := make([]string, 0, len(args)+1)
	full = append(full, "ffmpeg")
	full = append(full, args...)

	quoted := make([]string, len(full))
	for i, arg := range full {
		if goos == "windows" {
			quoted[i] = quoteWindowsArg(arg)
		} else {
			quoted[i] = quotePOSIXArg(arg)
		}
	}
	return strings.Join(quoted, " ")
}

func quotePOSIXArg(arg string) string {
	if arg == "" {
		return "''"
	}
	if isPOSIXSafe(arg) {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func isPOSIXSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.ContainsRune("@%_+=:,./-", rune(c))) {
			return false
		}
	}
	return true
}

func quoteWindowsArg(arg string) string {
	if arg != "" && isWindowsSafe(arg) {
		return arg
	}
	return `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
}

func isWindowsSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.ContainsRune(`-_./\:=+`, rune(c))) {
			return false
		}
	}
	return true
}

func nullOutputPath(goos string) string {
	if goos == "windows" {
		return "NUL"
	}
	return "/dev/null"
}

// escapeX265Path escapes characters that ffmpeg's x265-params option parser treats as separators or quotes.
func escapeX265Path(logDir string) string {
	joined := filepath.ToSlash(filepath.Join(logDir, "x265_2pass.log"))
	replacer := strings.NewReplacer(`\`, `\\`, `'`, `\'`, `:`, `\:`)
	return replacer.Replace(joined)
}

// bitrateTargets holds the calculated video bitrate constraints in bits per second.
type bitrateTargets struct {
	video   int64
	minrate int64
	maxrate int64
	bufsize int64
}

type passBuildInput struct {
	inputFile      string
	outputFile     string
	startTS        string
	endTS          string
	codec          CodecProfile
	codecName      string
	fpsFlag        string
	ffmpegMajor    int
	hasMajor       bool
	framerate      int
	tonemap        []FilterSpec
	videoFilters   []string
	audioMap       string // e.g. "0:a:0" or "[aout]", empty when no audio
	audioFilter    string // non-empty when amix is used
	audioBitrate   float64
	bitrate        bitrateTargets
	logDir         string // empty for display commands
	goos           string
	includeLogging bool
	loglevel       string
	progressFile   string
	overwrite      bool
}

// buildPass1Args constructs the argument list for a software encoder's first pass.
func buildPass1Args(in passBuildInput) []string {
	var args []string
	args = append(args, "-ss", in.startTS, "-to", in.endTS, "-i", in.inputFile)

	if len(in.videoFilters) > 0 {
		graph := "[0:v]" + strings.Join(in.videoFilters, ",") + "[vout]"
		args = append(args, "-filter_complex", graph, "-map", "[vout]")
	} else {
		args = append(args, "-map", "0:v")
	}

	args = append(args,
		"-c:v", in.codec.Encoder,
		"-b:v", strconv.FormatInt(in.bitrate.video, 10),
		"-minrate", strconv.FormatInt(in.bitrate.minrate, 10),
		"-maxrate", strconv.FormatInt(in.bitrate.maxrate, 10),
		"-bufsize", strconv.FormatInt(in.bitrate.bufsize, 10),
		"-pix_fmt", "yuv420p",
		"-"+in.fpsFlag, "cfr",
	)

	if in.framerate > 0 {
		args = append(args, "-r", strconv.Itoa(in.framerate))
	}

	if in.codecName == "x265" {
		x265Params := "pass=1"
		if in.logDir != "" {
			x265Params += ":stats=" + escapeX265Path(in.logDir)
		}
		args = append(args, "-x265-params", x265Params)
	} else {
		args = append(args, "-pass", "1")
		if in.logDir != "" {
			args = append(args, "-passlogfile", filepath.Join(in.logDir, "ffmpeg2pass"))
		}
	}

	args = append(args, "-f", "null")
	args = appendLoggingArgs(args, in)
	args = append(args, nullOutputPath(in.goos))
	return args
}

// buildPass2Args constructs the argument list for pass 2 (or the single pass of a hardware encoder).
func buildPass2Args(in passBuildInput) []string {
	var args []string
	if in.codec.VAAPI {
		// No device path lets FFmpeg auto-select a working VA-API device for hwupload.
		args = append(args, "-init_hw_device", "vaapi=va", "-filter_hw_device", "va")
	}

	args = append(args, "-ss", in.startTS, "-to", in.endTS, "-i", in.inputFile)

	// Build filter_complex from video filters (plus VA-API upload) and optional amix audio filter.
	videoFilters := append([]string(nil), in.videoFilters...)
	if in.codec.VAAPI {
		videoFilters = append(videoFilters, "format=nv12", "hwupload")
	}

	var graphParts []string
	videoMap := "0:v"
	if len(videoFilters) > 0 {
		graphParts = append(graphParts, "[0:v]"+strings.Join(videoFilters, ",")+"[vout]")
		videoMap = "[vout]"
	}
	if in.audioFilter != "" {
		graphParts = append(graphParts, in.audioFilter)
	}
	if len(graphParts) > 0 {
		args = append(args, "-filter_complex", strings.Join(graphParts, ";"))
	}

	args = append(args, "-map", videoMap)
	if in.audioMap != "" {
		args = append(args, "-map", in.audioMap)
	}

	args = append(args, "-c:v", in.codec.Encoder)
	args = appendCodecVideoOverrides(args, in.codecName, in.ffmpegMajor, in.hasMajor)

	args = append(args,
		"-b:v", strconv.FormatInt(in.bitrate.video, 10),
		"-minrate", strconv.FormatInt(in.bitrate.minrate, 10),
		"-maxrate", strconv.FormatInt(in.bitrate.maxrate, 10),
		"-bufsize", strconv.FormatInt(in.bitrate.bufsize, 10),
	)

	// 8-bit 4:2:0 ensures reliable playback on browsers, phones, and Discord.
	// VA-API omits -pix_fmt because it already uploaded nv12 frames to the GPU.
	if !in.codec.VAAPI {
		args = append(args, "-pix_fmt", "yuv420p")
	}

	args = append(args, "-"+in.fpsFlag, "cfr")

	if in.framerate > 0 {
		args = append(args, "-r", strconv.Itoa(in.framerate))
	}

	// Tone-mapped output is SDR now; tag it BT.709 so FFmpeg doesn't copy HDR metadata from the input.
	if len(in.tonemap) > 0 {
		args = append(args,
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
		)
	}

	if in.codecName == "x265" {
		x265Params := "pass=2"
		if in.logDir != "" {
			x265Params += ":stats=" + escapeX265Path(in.logDir)
		}
		args = append(args, "-x265-params", x265Params)
	} else if !in.codec.Hardware {
		args = append(args, "-pass", "2")
		if in.logDir != "" {
			args = append(args, "-passlogfile", filepath.Join(in.logDir, "ffmpeg2pass"))
		}
	}

	if in.audioMap != "" {
		args = append(args,
			"-c:a", audioEncoderForCodec(in.codecName),
			"-b:a", strconv.FormatInt(int64(mathRound(in.audioBitrate)), 10),
			"-ac", "2", // downmix surround tracks to stereo
		)
	}

	args = append(args, "-map_chapters", "-1")

	// Move MP4 index to the front so shared videos start playing immediately (not applicable to WebM/VP9).
	if !strings.Contains(in.codecName, "vp9") {
		args = append(args, "-movflags", "+faststart")
	}

	args = appendLoggingArgs(args, in)
	if in.overwrite {
		args = append(args, "-y")
	}
	args = append(args, in.outputFile)
	return args
}

func appendLoggingArgs(args []string, in passBuildInput) []string {
	if !in.includeLogging {
		return args
	}
	args = append(args, "-loglevel", in.loglevel, "-stats")
	if in.progressFile != "" {
		args = append(args, "-progress", in.progressFile)
	}
	return args
}

func appendCodecVideoOverrides(args []string, codec string, major int, hasMajor bool) []string {
	switch codec {
	case "x265", "hevc_videotoolbox":
		args = append(args, "-tag:v", "hvc1")
	case "vp9":
		args = append(args, "-row-mt", "1", "-cpu-used", "5", "-deadline", "good")
	case "av1":
		args = append(args, "-tag:v", "av01", "-row-mt", "1", "-cpu-used", "8")
	case "h264_nvenc":
		if !hasMajor || major >= 5 {
			args = append(args, "-preset", "p7")
		}
	case "hevc_nvenc":
		args = append(args, "-tag:v", "hvc1")
		if !hasMajor || major >= 5 {
			args = append(args, "-preset", "p7")
		}
	case "av1_nvenc":
		args = append(args, "-tag:v", "av01")
		if !hasMajor || major >= 5 {
			args = append(args, "-preset", "p7")
		}
	case "h264_amf":
		args = append(args, "-quality", "quality")
	case "hevc_amf":
		args = append(args, "-tag:v", "hvc1", "-quality", "quality")
	case "av1_amf":
		args = append(args, "-tag:v", "av01", "-quality", "high_quality")
	case "h264_vaapi":
		args = append(args, "-rc_mode", "VBR")
	case "av1_vaapi":
		args = append(args, "-tag:v", "av01", "-rc_mode", "VBR")
	}
	return args
}

func audioEncoderForCodec(codec string) string {
	switch codec {
	case "vp9", "av1", "av1_nvenc", "av1_amf", "av1_vaapi":
		return "libopus"
	default:
		return "aac"
	}
}

func mathRound(v float64) float64 {
	if v >= 0 {
		return float64(int64(v + 0.5))
	}
	return float64(int64(v - 0.5))
}
