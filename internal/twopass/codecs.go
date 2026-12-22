package twopass

import "runtime"

// FallbackAudioBitrate is the audio bitrate (bps) used when an input doesn't report one.
// It matches the -a / --audio-br default of 96 kbps.
const (
	FallbackAudioBitrate     = 96_000
	FallbackAudioBitrateKbps = 96
)

// CodecProfile describes one ff4d codec choice, its FFmpeg encoder name, and OS limits.
type CodecProfile struct {
	Name     string // ff4d flag value, e.g. "x264"
	Encoder  string // FFmpeg -c:v value, e.g. "libx264"
	Label    string // Web UI dropdown label
	Hardware bool   // hardware encoders run single-pass and ignore two-pass stats
	VAAPI    bool   // VA-API encoders require uploading nv12 frames to the GPU
	GOOS     string // empty means offered on every OS; otherwise "darwin", "windows", or "linux"
}

// CodecProfiles lists all supported codecs from most compatible to least compatible.
// No hevc_vaapi: Mesa's AMD driver writes HEVC streams that decode with the wrong QP once tagged hvc1.
var CodecProfiles = []CodecProfile{
	{Name: "x264", Encoder: "libx264", Label: "x264 (.mp4)"},
	{Name: "h264_nvenc", Encoder: "h264_nvenc", Label: "H264 NVENC (.mp4)", Hardware: true},
	{Name: "h264_amf", Encoder: "h264_amf", Label: "H264 AMF (AMD, .mp4)", Hardware: true, GOOS: "windows"},
	{Name: "h264_vaapi", Encoder: "h264_vaapi", Label: "H264 VA-API (AMD/Intel, .mp4)", Hardware: true, VAAPI: true, GOOS: "linux"},
	{Name: "h264_videotoolbox", Encoder: "h264_videotoolbox", Label: "H264 VideoToolbox (macOS, .mp4)", Hardware: true, GOOS: "darwin"},
	{Name: "x265", Encoder: "libx265", Label: "x265 (.mp4)"},
	{Name: "hevc_nvenc", Encoder: "hevc_nvenc", Label: "HEVC NVENC (.mp4)", Hardware: true},
	{Name: "hevc_amf", Encoder: "hevc_amf", Label: "HEVC AMF (AMD, .mp4)", Hardware: true, GOOS: "windows"},
	{Name: "hevc_videotoolbox", Encoder: "hevc_videotoolbox", Label: "HEVC VideoToolbox (macOS, .mp4)", Hardware: true, GOOS: "darwin"},
	{Name: "vp9", Encoder: "libvpx-vp9", Label: "VP9 (.webm)"},
	{Name: "av1", Encoder: "libaom-av1", Label: "AV1 (.mp4)"},
	{Name: "av1_nvenc", Encoder: "av1_nvenc", Label: "AV1 NVENC (.mp4)", Hardware: true},
	{Name: "av1_amf", Encoder: "av1_amf", Label: "AV1 AMF (AMD, .mp4)", Hardware: true, GOOS: "windows"},
	{Name: "av1_vaapi", Encoder: "av1_vaapi", Label: "AV1 VA-API (AMD/Intel, .mp4)", Hardware: true, VAAPI: true, GOOS: "linux"},
}

// LookupCodec returns the profile for name, or false if it isn't a known ff4d codec.
func LookupCodec(name string) (CodecProfile, bool) {
	for _, profile := range CodecProfiles {
		if profile.Name == name {
			return profile, true
		}
	}
	return CodecProfile{}, false
}

// AvailableCodecs returns the codec names offered on the current operating system.
func AvailableCodecs() []string {
	return AvailableCodecsForOS(runtime.GOOS)
}

// AvailableCodecsForOS returns the codec names offered on goos ("darwin", "windows", "linux").
// We don't probe the GPU upfront because failing cleanly on encode is faster and more reliable.
func AvailableCodecsForOS(goos string) []string {
	codecs := make([]string, 0, len(CodecProfiles))
	for _, profile := range CodecProfiles {
		if profile.GOOS == "" || profile.GOOS == goos {
			codecs = append(codecs, profile.Name)
		}
	}
	return codecs
}
