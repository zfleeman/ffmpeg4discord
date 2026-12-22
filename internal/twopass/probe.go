package twopass

import (
	"encoding/json"
	"strconv"
	"strings"
)

// HDRTransfers lists ffprobe color_transfer values that indicate HDR video: PQ (HDR10/Dolby Vision) and HLG.
var HDRTransfers = map[string]bool{
	"smpte2084":    true,
	"arib-std-b67": true,
}

// ProbeData holds the parsed JSON output from ffprobe.
type ProbeData struct {
	ProgramVersion ProgramVersion `json:"program_version"`
	Format         ProbeFormat    `json:"format"`
	Streams        []ProbeStream  `json:"streams"`
}

// ProgramVersion corresponds to ffprobe's -show_program_version section.
type ProgramVersion struct {
	Version       string `json:"version"`
	Configuration string `json:"configuration"`
}

// ProbeFormat corresponds to ffprobe's format section.
type ProbeFormat struct {
	Duration string `json:"duration"`
	Size     string `json:"size"`
}

// SideData holds stream side-data entries such as Display Matrix rotation.
type SideData struct {
	SideDataType string `json:"side_data_type"`
	Rotation     *int   `json:"rotation,omitempty"`
}

// ProbeStream holds typed metadata for a media stream plus all raw fields for Web UI inspection.
type ProbeStream struct {
	Index         int               `json:"index"`
	CodecType     string            `json:"codec_type"`
	Width         int               `json:"width"`
	Height        int               `json:"height"`
	RFrameRate    string            `json:"r_frame_rate"`
	BitRate       string            `json:"bit_rate"`
	ColorTransfer string            `json:"color_transfer"`
	Tags          map[string]string `json:"tags"`
	SideDataList  []SideData        `json:"side_data_list"`
	Raw           map[string]any    `json:"-"`
}

// UnmarshalJSON populates both the typed fields and Raw map for each stream.
func (s *ProbeStream) UnmarshalJSON(data []byte) error {
	type alias ProbeStream
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = ProbeStream(decoded)
	s.Raw = raw
	return nil
}

// FilterSpec represents one FFmpeg filter and its key=value arguments in deterministic order.
type FilterSpec struct {
	Name string
	Args string
}

// String renders the filter for an FFmpeg filtergraph, e.g. "scale=1280:720".
func (f FilterSpec) String() string {
	if f.Args == "" {
		return f.Name
	}
	return f.Name + "=" + f.Args
}

// FFmpegMajorVersion parses FFmpeg's major version from probe's program_version section.
// Returns (0, false) for git/nightly builds like "N-119043-g1234567" or missing data.
func FFmpegMajorVersion(probe ProbeData) (int, bool) {
	version := probe.ProgramVersion.Version
	if version == "" {
		return 0, false
	}
	first := strings.SplitN(version, ".", 2)[0]
	first = strings.TrimLeft(first, "nN")
	major, err := strconv.Atoi(first)
	if err != nil {
		return 0, false
	}
	return major, true
}

// FPSModeFlag returns the CFR flag name this system's FFmpeg supports.
// FFmpeg 5.0 replaced -vsync with -fps_mode and 9.0 removed -vsync; nightly builds assume modern flags.
func FPSModeFlag(probe ProbeData) string {
	major, ok := FFmpegMajorVersion(probe)
	if !ok || major >= 5 {
		return "fps_mode"
	}
	return "vsync"
}

// TonemapFilters returns the HDR-to-SDR filter chain supported by this FFmpeg build, or nil if unavailable.
// Both chains convert to linear light, apply the mobius curve, and convert back to BT.709 SDR.
func TonemapFilters(probe ProbeData) []FilterSpec {
	tonemap := FilterSpec{Name: "tonemap", Args: "tonemap=mobius:desat=0"}

	if strings.Contains(probe.ProgramVersion.Configuration, "--enable-libzimg") {
		return []FilterSpec{
			{Name: "zscale", Args: "t=linear:npl=203"},
			{Name: "format", Args: "pix_fmts=gbrpf32le"},
			{Name: "zscale", Args: "p=bt709"},
			tonemap,
			{Name: "zscale", Args: "t=bt709:m=bt709:r=tv"},
		}
	}

	major, ok := FFmpegMajorVersion(probe)
	if !ok || major >= 8 {
		return []FilterSpec{
			{Name: "scale", Args: "out_transfer=linear:out_primaries=bt709"},
			{Name: "format", Args: "pix_fmts=gbrpf32le"},
			tonemap,
			{
				Name: "scale",
				Args: "in_transfer=linear:in_primaries=bt709:out_transfer=bt709:out_primaries=bt709:out_color_matrix=bt709:out_range=tv",
			},
		}
	}

	return nil
}
