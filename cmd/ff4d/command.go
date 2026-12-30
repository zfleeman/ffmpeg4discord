package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// codec is one of the choices for --codec, with the ffmpeg options that make it work well for small clips.
type codec struct {
	name      string   // what the user types
	label     string   // what the web page calls it
	encoder   string   // ffmpeg's name for it
	gpu       gpuAPI   // how it reaches the GPU, or noGPU
	os        string   // the only system it's offered on, or "" for all of them
	audio     string   // the audio encoder to pair it with
	extension string   // the output file's extension
	options   []string // extra options for the pass that writes the video

	evenSize       bool // can't encode an odd width or height
	x265Params     bool // takes its two-pass settings in -x265-params
	quietFirstPass bool // the first pass doesn't write any video, so ffmpeg never has a time to report
}

// gpuAPI is the way an encoder reaches the GPU. Each graphics card company has its own.
type gpuAPI int

const (
	noGPU        gpuAPI = iota // a software encoder, which runs on the CPU
	nvenc                      // NVIDIA
	amf                        // AMD on Windows
	vaapi                      // AMD and Intel on Linux
	videoToolbox               // Macs
)

// The tags tell players what kind of video is in the file. Apple devices won't play HEVC without hvc1.
var (
	hvc1 = []string{"-tag:v", "hvc1"}
	av01 = []string{"-tag:v", "av01"}
)

// codecs is ordered from most to least compatible.
//
// A size-capped clip is short on bits, so AMF uses its best-quality preset. NVENC's is in passes(), because it
// depends on the ffmpeg version. ffmpeg already picks variable bitrate for both because -maxrate is set.
//
// AMF also runs on Linux, but only with AMD's separate AMF runtime, so Linux users get VA-API instead.
//
// There's no hevc_vaapi: with Mesa's AMD driver (seen with Mesa 26.2 on an RX 9070 XT), the header ffmpeg writes
// into the MP4 has a different starting quality (QP) than the driver writes into the stream. The hvc1 tag drops the
// stream's copy, so every frame decodes wrong.
var codecs = []codec{
	{
		name: "x264", label: "x264", encoder: "libx264",
		audio: "aac", extension: ".mp4", evenSize: true,
	},
	{
		name: "h264_nvenc", label: "H264 NVENC", encoder: "h264_nvenc", gpu: nvenc,
		audio: "aac", extension: ".mp4",
	},
	{
		name: "h264_amf", label: "H264 AMF, AMD", encoder: "h264_amf", gpu: amf, os: "windows",
		audio: "aac", extension: ".mp4",
		options: []string{"-quality", "quality"},
	},
	{
		name: "h264_vaapi", label: "H264 VA-API, AMD/Intel", encoder: "h264_vaapi", gpu: vaapi, os: "linux",
		audio: "aac", extension: ".mp4",
		options: []string{"-rc_mode", "VBR"},
	},
	{
		name: "h264_videotoolbox", label: "H264 VideoToolbox, macOS", encoder: "h264_videotoolbox", gpu: videoToolbox, os: "darwin",
		audio: "aac", extension: ".mp4",
	},
	{
		name: "x265", label: "x265", encoder: "libx265",
		audio: "aac", extension: ".mp4", evenSize: true, x265Params: true,
		options: hvc1,
	},
	{
		name: "hevc_nvenc", label: "HEVC NVENC", encoder: "hevc_nvenc", gpu: nvenc,
		audio: "aac", extension: ".mp4",
		options: hvc1,
	},
	{
		name: "hevc_amf", label: "HEVC AMF, AMD", encoder: "hevc_amf", gpu: amf, os: "windows",
		audio: "aac", extension: ".mp4",
		options: append([]string{"-quality", "quality"}, hvc1...),
	},
	{
		name: "hevc_videotoolbox", label: "HEVC VideoToolbox, macOS", encoder: "hevc_videotoolbox", gpu: videoToolbox, os: "darwin",
		audio: "aac", extension: ".mp4",
		options: hvc1,
	},
	{
		name: "vp9", label: "VP9", encoder: "libvpx-vp9",
		audio: "libopus", extension: ".webm", quietFirstPass: true,
		options: []string{"-row-mt", "1", "-cpu-used", "5", "-deadline", "good"},
	},
	{
		name: "av1", label: "AV1", encoder: "libaom-av1",
		audio: "libopus", extension: ".mp4", quietFirstPass: true,
		options: append([]string{"-row-mt", "1", "-cpu-used", "8"}, av01...),
	},
	{
		name: "av1_nvenc", label: "AV1 NVENC", encoder: "av1_nvenc", gpu: nvenc,
		audio: "libopus", extension: ".mp4",
		options: av01,
	},
	{
		name: "av1_amf", label: "AV1 AMF, AMD", encoder: "av1_amf", gpu: amf, os: "windows",
		audio: "libopus", extension: ".mp4",
		options: append([]string{"-quality", "high_quality"}, av01...),
	},
	{
		name: "av1_vaapi", label: "AV1 VA-API, AMD/Intel", encoder: "av1_vaapi", gpu: vaapi, os: "linux",
		audio: "libopus", extension: ".mp4",
		options: append([]string{"-rc_mode", "VBR"}, av01...),
	},
}

// available reports whether this operating system can use the codec.
func (c codec) available() bool {
	if c.gpu == nvenc && runtime.GOOS == "darwin" {
		return false // NVIDIA doesn't make drivers for current Macs
	}
	return c.os == "" || c.os == runtime.GOOS
}

// hardware reports whether the codec uses the GPU. Those ignore ffmpeg's two-pass stats, so they get a single pass.
func (c codec) hardware() bool { return c.gpu != noGPU }

// findCodec looks up a codec by the name the user typed.
func findCodec(name string) (codec, error) {
	i := slices.IndexFunc(codecs, func(c codec) bool { return c.name == name })
	if i == -1 {
		return codec{}, fmt.Errorf("unknown codec %q: use one of %s", name, strings.Join(availableCodecs(), ", "))
	}
	return codecs[i], nil
}

// availableCodecs lists the codecs this operating system can use. It doesn't check for a GPU, because there's no
// cheap way to tell. An encode that fails for that reason explains it.
func availableCodecs() []string {
	var names []string
	for _, c := range codecs {
		if c.available() {
			names = append(names, c.name)
		}
	}
	return names
}

// plan is an encode that has passed every check and is ready to run.
type plan struct {
	video    *video
	settings settings
	codec    codec
	clip     clip
	output   string   // the file to write
	warnings []string // things the user should know that don't stop the encode

	videoFilter string // ffmpeg's filter graph for the video, ending in [v], or ""
	audioFilter string // the same for mixed or mono audio, ending in [a], or ""
}

// pass is one run of ffmpeg.
type pass struct {
	name string // "first", "second", or "single" for hardware encoders
	args []string
}

// newPlan checks the settings against the video and works out everything that stays the same between retries. Its error
// has every problem it found, so the user can fix them all at once. splitErrors separates them.
func newPlan(v *video, s settings) (*plan, error) {
	p := &plan{video: v, settings: s}
	if s.filenameTimes && !fileNameTimes.MatchString(filepath.Base(v.path)) {
		p.warn("The file name doesn't start with a time like 000120, so ff4d is using the whole video.")
	}
	if s.frameRate > v.fps {
		p.warn("The frame rate you asked for (%d) is higher than the video's (%d), so ff4d is keeping %d.",
			s.frameRate, v.fps, v.fps)
	}

	var codecErr, clipErr, filterErr error
	p.codec, codecErr = findCodec(s.codec)
	p.clip, clipErr = s.clip(v)
	p.videoFilter, filterErr = p.buildVideoFilter()
	// Join skips the ones that are nil, and returns nil when they all are
	err := errors.Join(s.checkNumbers(v), codecErr, clipErr, p.checkTracks(), p.checkOpusBitrate(), filterErr, p.chooseOutput())
	if err != nil {
		return nil, err
	}

	p.audioFilter = p.buildAudioFilter()
	// This needs the clip's length and the audio, so it has to wait until those are right
	if _, err := p.videoBitrate(s.targetMiB); err != nil {
		return nil, err
	}
	return p, nil
}

// checkNumbers rejects sizes and rates that can't work. "nan" counts as a number to Go's flags, but comparing anything
// with it is false, so !(x > 0) catches it and x <= 0 wouldn't.
func (s settings) checkNumbers(v *video) error {
	var problems []error
	if !(s.targetMiB > 0) {
		problems = append(problems, errors.New("the target size (-s) must be a number above 0"))
	}
	if s.targetMiB > v.sizeMiB {
		problems = append(problems, fmt.Errorf("the target size (%.2f MiB) is larger than the video (%.2f MiB)\n"+
			"Pick a smaller size with -s. Without it, the target is %d MiB.\n"+
			"ff4d counts in MiB (1,048,576 bytes), and macOS Finder shows MB (1,000,000 bytes), so the numbers may differ",
			s.targetMiB, v.sizeMiB, defaultTargetMiB))
	}
	if !(s.audioKbps >= 0) {
		problems = append(problems, errors.New(
			"the audio bitrate (-a) must be a number, e.g. 96, or 0 for the video's own bitrate"))
	}
	if s.frameRate < 0 {
		problems = append(problems, errors.New("the frame rate (-f) can't be negative"))
	}
	return errors.Join(problems...)
}

func (p *plan) warn(format string, args ...any) {
	p.warnings = append(p.warnings, fmt.Sprintf(format, args...))
}

// hasAudio reports whether the output gets an audio track.
func (p *plan) hasAudio() bool {
	return !p.settings.noAudio && len(p.video.audio) > 0
}

// audioKbps is the output's audio bitrate, or 0 without audio.
func (p *plan) audioKbps() float64 {
	if !p.hasAudio() {
		return 0
	}
	if p.settings.audioKbps > 0 {
		return p.settings.audioKbps
	}
	return p.video.sourceAudioKbps()
}

// channels is how many audio channels the output gets.
func (p *plan) channels() int {
	if p.settings.mono {
		return 1
	}
	return 2 // stereo, because 5.1 audio needs more bitrate than these clips can spare
}

// videoBitrate returns the bits per second that fit the clip into targetMiB, after making room for the audio.
func (p *plan) videoBitrate(targetMiB float64) (int, error) {
	seconds := p.clip.length().Seconds()
	kbps := math.Floor(targetMiB*8192/seconds - p.audioKbps()) // 1 MiB is 8192 kilobits
	if kbps <= 0 {
		return 0, fmt.Errorf("a target of %.2f MiB is too small for a %g-second clip with %g kbps audio: there's no "+
			"bitrate left for video\nTry a larger target size (-s), a shorter clip, a lower audio bitrate (-a), or no audio (-an)",
			targetMiB, seconds, p.audioKbps())
	}
	return int(kbps) * 1000, nil
}

// checkTracks rejects a --tracks number that isn't in the video.
func (p *plan) checkTracks() error {
	if p.settings.noAudio {
		return nil // no tracks are used, so the numbers don't matter
	}
	count := len(p.video.audio)
	for _, track := range p.settings.tracks {
		if track >= 0 && track < count {
			continue
		}
		switch count {
		case 0:
			return fmt.Errorf("audio track %d doesn't exist: this video has no audio", track)
		case 1:
			return fmt.Errorf("audio track %d doesn't exist: this video has 1 audio track, numbered 0", track)
		default:
			return fmt.Errorf("audio track %d doesn't exist: this video has %d audio tracks, numbered 0 to %d",
				track, count, count-1)
		}
	}
	return nil
}

// checkOpusBitrate rejects a bitrate that makes ffmpeg's Opus encoder fail. AAC lowers it to what it can use instead.
func (p *plan) checkOpusBitrate() error {
	limit := 256 * p.channels()
	if p.codec.audio != "libopus" || p.audioKbps() <= float64(limit) {
		return nil
	}
	kind := "stereo"
	if p.settings.mono {
		kind = "mono"
	}
	return fmt.Errorf("%g kbps is too high for %s audio with %s: use an audio bitrate (-a) of %d or less",
		p.audioKbps(), kind, p.codec.name, limit)
}

// buildVideoFilter crops, then resizes, then converts HDR, so that the slow HDR step has as few pixels as possible to
// work on. It returns "" when the video doesn't need any filters.
func (p *plan) buildVideoFilter() (string, error) {
	var filters []string
	var problems []error
	v, s := p.video, p.settings
	width, height := v.width, v.height

	if s.crop != "" {
		crop, err := parseCrop(s.crop)
		// ffmpeg wouldn't fail here. It quietly moves the crop inside the frame, which isn't what was asked for.
		if err == nil && (crop.x+crop.width > width || crop.y+crop.height > height) {
			err = fmt.Errorf("the crop (-x) %s goes past the edge of the %dx%d video: keep x offset + width at "+
				"most %d and y offset + height at most %d", s.crop, width, height, width, height)
		}
		if err != nil {
			problems = append(problems, err)
		} else {
			filters = append(filters, fmt.Sprintf("crop=%d:%d:%d:%d", crop.width, crop.height, crop.x, crop.y))
			width, height = crop.width, crop.height
		}
	}

	if s.resolution != "" {
		newWidth, newHeight, err := parseResolution(s.resolution, height)
		if err != nil {
			problems = append(problems, err)
		}
		filters = append(filters, fmt.Sprintf("scale=%d:%d", newWidth, newHeight))
		// Comparing width/height as fractions would compare rounded numbers, so multiply across instead
		if newWidth != keepRatio && newWidth*height != newHeight*width {
			p.warn("The resolution %s has a different shape than the %dx%d picture, so the video will look stretched.",
				s.resolution, width, height)
		}
		width, height = newWidth, newHeight
	}
	if len(problems) > 0 {
		return "", errors.Join(problems...)
	}

	if p.codec.evenSize && (width%2 != 0 || height%2 != 0) {
		if len(filters) > 0 {
			return "", errors.New(oddSizeMessage(p.codec.name, s))
		}
		// The video itself has an odd size, which isn't the user's mistake, so cut off the extra row or column
		evenWidth, evenHeight := width/2*2, height/2*2
		filters = append(filters, fmt.Sprintf("crop=%d:%d:0:0", evenWidth, evenHeight))
		p.warn("%s needs an even width and height, so ff4d is trimming this %dx%d video to %dx%d. "+
			"To scale it instead, use a resolution (-r) like %d.",
			p.codec.name, width, height, evenWidth, evenHeight, evenHeight)
	}

	if v.hdr {
		if tonemap := v.ffmpeg.tonemapFilters(); tonemap != "" {
			filters = append(filters, tonemap)
		} else {
			p.warn("This video is HDR, but your ffmpeg can't convert it to SDR, so the output may look washed out. " +
				"It needs ffmpeg 8.0 or newer, or a build with zscale (libzimg).")
		}
	}
	if p.codec.gpu == vaapi {
		// VA-API encoders only take frames that are already on the GPU. The filters before this run on the CPU.
		filters = append(filters, "format=nv12", "hwupload")
	}

	if len(filters) == 0 {
		return "", nil
	}
	return "[0:v]" + strings.Join(filters, ",") + "[v]", nil
}

// buildAudioFilter mixes the chosen tracks into one, then mixes that down to mono. It returns "" when the settings don't
// ask for either.
func (p *plan) buildAudioFilter() string {
	s := p.settings
	if !p.hasAudio() {
		return ""
	}
	if !s.mix && !s.mono {
		return ""
	}
	tracks := p.tracks()
	var filters []string
	if s.mix {
		normalize := 0
		if s.mixNormalize {
			normalize = 1
		}
		filters = append(filters, fmt.Sprintf("amix=inputs=%d:normalize=%d", len(tracks), normalize))
	} else {
		tracks = tracks[:1] // without mixing, only the first one is kept
	}
	if s.mono {
		// ffmpeg adds the channels together, which distorts loud audio. rematrix_maxval=1 turns them down to fit.
		filters = append(filters, "aresample=rematrix_maxval=1", "aformat=channel_layouts=mono")
	}

	inputs := ""
	for _, track := range tracks {
		inputs += fmt.Sprintf("[0:a:%d]", track)
	}
	return inputs + strings.Join(filters, ",") + "[a]"
}

func oddSizeMessage(codecName string, s settings) string {
	if s.resolution != "" {
		return fmt.Sprintf("%s needs an even width and height, but the resolution (-r) is %s: use even numbers, "+
			"e.g. 1280x720 or 720", codecName, s.resolution)
	}
	return fmt.Sprintf("%s needs an even width and height, but the crop (-x) is %s: use an even crop width and height, "+
		"or set an even resolution (-r)", codecName, s.crop)
}

// tracks lists the audio tracks the user picked, or all of them.
func (p *plan) tracks() []int {
	if len(p.settings.tracks) > 0 {
		return p.settings.tracks
	}
	all := make([]int, len(p.video.audio))
	for i := range all {
		all[i] = i
	}
	return all
}

// chooseOutput sets the file to write. A folder gets a generated name, and the extension has to match the codec.
func (p *plan) chooseOutput() error {
	output, err := filepath.Abs(p.settings.output) // "" becomes the current folder
	if err != nil {
		return err
	}
	extension := p.codec.extension

	if info, err := os.Stat(output); err == nil && info.IsDir() {
		name := filepath.Base(p.video.path)
		name = strings.ReplaceAll(strings.TrimSuffix(name, filepath.Ext(name)), " ", "_")
		// Go writes time formats as an example date: 2006 is the year, 01 the month, 02 the day, and so on
		p.output = filepath.Join(output, fmt.Sprintf("small_%s_%s_%s%s",
			name, p.codec.name, time.Now().Format("20060102150405"), extension))
		return nil
	}

	if endsInSlash(p.settings.output) {
		return fmt.Errorf("the output folder (-o) %s doesn't exist", output)
	}
	if info, err := os.Stat(filepath.Dir(output)); err != nil || !info.IsDir() {
		return fmt.Errorf("the output folder (-o) %s doesn't exist", filepath.Dir(output))
	}

	if old := filepath.Ext(output); old != extension {
		output = strings.TrimSuffix(output, old) + extension
		p.warn("%s videos need a %s file, so ff4d is saving to %s.", p.codec.name, extension, filepath.Base(output))
	}
	if original, err := os.Stat(p.video.path); err == nil {
		if existing, err := os.Stat(output); err == nil && os.SameFile(original, existing) {
			return errors.New("the output (-o) is the video itself: pick another name, so the original isn't lost")
		}
	}
	p.output = output
	return nil
}

// endsInSlash reports whether a path is written like a folder, e.g. "clips/". filepath.Abs removes that slash.
func endsInSlash(path string) bool {
	return path != "" && os.IsPathSeparator(path[len(path)-1])
}

// passes returns the ffmpeg arguments for each run. Retries call it again with a lower targetMiB.
//
// statsFolder is where the first pass leaves its notes for the second. When it's "", ffmpeg uses the current folder,
// which is what the user wants when they copy a command into a terminal.
func (p *plan) passes(targetMiB float64, statsFolder string) ([]pass, error) {
	bitrate, err := p.videoBitrate(targetMiB)
	if err != nil {
		return nil, err
	}
	s := p.settings

	var input []string
	if p.codec.gpu == vaapi {
		// No device path, so ffmpeg finds a working one itself. The hwupload filter sends the frames to it.
		input = append(input, "-init_hw_device", "vaapi=va", "-filter_hw_device", "va")
	}
	input = append(input, "-ss", timestamp(p.clip.start), "-to", timestamp(p.clip.end), "-i", p.video.path)

	// What both passes share. The second pass has to see the same frames as the first, or its stats won't line up.
	shared := []string{"-c:v", p.codec.encoder}
	shared = append(shared,
		"-b:v", strconv.Itoa(bitrate),
		"-minrate", strconv.Itoa(bitrate/2),
		"-maxrate", strconv.Itoa(bitrate/100*145),
		"-bufsize", strconv.Itoa(bitrate*2))
	if p.codec.gpu != vaapi { // VA-API frames are already nv12
		// 8-bit 4:2:0 is the only format that browsers, phones, and Discord reliably play
		shared = append(shared, "-pix_fmt", "yuv420p")
	}
	if s.frameRate > 0 && s.frameRate < p.video.fps {
		shared = append(shared, "-r", strconv.Itoa(s.frameRate))
	}
	// Game recorders often write a variable frame rate, so ask for a constant one. ffmpeg 5 renamed the option.
	if p.video.ffmpeg.atLeast(5) {
		shared = append(shared, "-fps_mode", "cfr")
	} else {
		shared = append(shared, "-vsync", "cfr")
	}

	videoMap := []string{"-map", "0:v:0"} // only the first one, because cover art counts as a video stream too
	if p.videoFilter != "" {
		videoMap = []string{"-map", "[v]"}
	}

	final := slices.Concat(videoMap, p.audioMap(), shared, p.codec.options)
	// p7 is NVENC's best quality. ffmpeg 4.3 added that name, but we can't tell 4.3 from 4.2, so 4 keeps its default.
	if p.codec.gpu == nvenc && p.video.ffmpeg.atLeast(5) {
		final = append(final, "-preset", "p7")
	}
	if p.video.hdr && p.video.ffmpeg.tonemapFilters() != "" {
		// The video is SDR now. Without these, ffmpeg copies the source's HDR labels.
		final = append(final, "-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709")
	}
	if p.hasAudio() {
		final = append(final, "-c:a", p.codec.audio, "-b:a", strconv.Itoa(int(p.audioKbps()*1000)),
			"-ac", strconv.Itoa(p.channels()))
	}
	final = append(final, "-map_chapters", "-1") // chapters from the full video would make the clip look too long
	if p.codec.extension == ".mp4" {
		final = append(final, "-movflags", "+faststart") // moves the index to the front, so a shared video starts sooner
	}

	if p.codec.hardware() {
		return []pass{{"single", slices.Concat(input, filterArgs(p.videoFilter, p.audioFilter), final, []string{p.output})}}, nil
	}
	// The first pass has no audio, and ffmpeg fails when a filter's result isn't used, so it leaves out the audio mix
	first := slices.Concat(input, filterArgs(p.videoFilter), videoMap, shared, p.statsArgs(1, statsFolder), []string{"-f", "null", os.DevNull})
	second := slices.Concat(input, filterArgs(p.videoFilter, p.audioFilter), final, p.statsArgs(2, statsFolder), []string{p.output})
	return []pass{{"first", first}, {"second", second}}, nil
}

// audioMap picks the audio for the output.
func (p *plan) audioMap() []string {
	switch {
	case !p.hasAudio():
		return nil
	case p.audioFilter != "":
		return []string{"-map", "[a]"}
	default:
		// The bitrate budget covers one audio track, so without mixing, only the first one is kept
		return []string{"-map", fmt.Sprintf("0:a:%d", p.tracks()[0])}
	}
}

// filterArgs joins the filter graphs that aren't empty into one option.
func filterArgs(graphs ...string) []string {
	graphs = slices.DeleteFunc(graphs, func(graph string) bool { return graph == "" })
	if len(graphs) == 0 {
		return nil
	}
	return []string{"-filter_complex", strings.Join(graphs, ";")}
}

// x265Special matches the characters that ffmpeg treats as punctuation in -x265-params.
var x265Special = regexp.MustCompile(`[\\':]`)

// statsArgs tells a two-pass encoder which pass this is and where to keep its stats.
func (p *plan) statsArgs(number int, folder string) []string {
	if p.codec.x265Params {
		params := fmt.Sprintf("pass=%d", number)
		if folder != "" {
			// x265 ignores -passlogfile. A Windows path has a colon after the drive letter, which needs a backslash.
			path := filepath.ToSlash(filepath.Join(folder, "x265_2pass.log"))
			params += ":stats=" + x265Special.ReplaceAllString(path, `\$0`)
		}
		return []string{"-x265-params", params}
	}
	args := []string{"-pass", strconv.Itoa(number)}
	if folder != "" {
		args = append(args, "-passlogfile", filepath.Join(folder, "ffmpeg2pass"))
	}
	return args
}

// Arguments made of only these characters don't need quotes in a terminal.
var (
	safeInShell   = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
	safeOnWindows = regexp.MustCompile(`^[A-Za-z0-9_+=:./\\-]+$`)
)

// joinForDisplay turns arguments into text the user can paste into their terminal.
func joinForDisplay(args []string) string {
	return quoteArgs(args, runtime.GOOS)
}

func quoteArgs(args []string, goos string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		switch {
		case goos == "windows" && !safeOnWindows.MatchString(arg):
			words[i] = `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"` // double quotes work in both cmd and PowerShell
		case goos != "windows" && !safeInShell.MatchString(arg):
			words[i] = "'" + strings.ReplaceAll(arg, "'", `'"'"'`) + "'"
		default:
			words[i] = arg
		}
	}
	return strings.Join(words, " ")
}
