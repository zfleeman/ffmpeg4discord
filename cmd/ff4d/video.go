package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// fallbackAudioKbps is used when the video doesn't report an audio bitrate. MKV files, like OBS recordings, don't.
const fallbackAudioKbps = 96

// bytesPerMiB converts between bytes and mebibytes. macOS Finder shows megabytes, so its sizes look a little larger.
const bytesPerMiB = 1024 * 1024

// video is what ff4d knows about the input file. It's read once and never changes.
type video struct {
	path          string
	duration      time.Duration
	sizeMiB       float64
	width, height int // as ffmpeg's filters see them, after any rotation
	fps           int // rounded
	audio         []audioTrack
	hdr           bool
	ffmpeg        ffmpegBuild
	details       []streamDetails // everything ffprobe said, for the web page
}

// audioTrack is one of the video's audio tracks. Kbps is 0 when the file doesn't say.
//
// Its fields are capitalized because the web page's template can only read names that are.
type audioTrack struct {
	Title string
	Kbps  float64
}

// streamDetails is ffprobe's description of one stream, in its own order. The template reads these fields too.
type streamDetails struct {
	Kind   string   // "video", "audio", and so on
	Fields []string // e.g. "codec_name: h264"
}

// ffmpegBuild describes the installed ffmpeg. It's ffprobe's version, but the two are always installed together.
type ffmpegBuild struct {
	version       string // e.g. "9.0.1", "n7.1", "4.4.2-0ubuntu0.22.04.1", or "N-119043-g1234567" for a nightly
	configuration string // the options it was built with
}

// probeOutput is the part of ffprobe's JSON that ff4d uses. ffprobe puts many of its numbers in quotes.
type probeOutput struct {
	ProgramVersion struct {
		Version       string `json:"version"`
		Configuration string `json:"configuration"`
	} `json:"program_version"`
	Format struct {
		Duration string `json:"duration"`
		Size     string `json:"size"`
	} `json:"format"`
	Streams []struct {
		CodecType     string            `json:"codec_type"`
		Width         int               `json:"width"`
		Height        int               `json:"height"`
		FrameRate     string            `json:"r_frame_rate"`
		BitRate       string            `json:"bit_rate"`
		ColorTransfer string            `json:"color_transfer"`
		Tags          map[string]string `json:"tags"`
		SideData      []struct {
			Rotation *float64 `json:"rotation"` // a pointer, so "no rotation given" is different from 0
		} `json:"side_data_list"`
	} `json:"streams"`
}

// readVideo runs ffprobe on a file and picks out what ff4d needs.
func readVideo(path string) (*video, error) {
	// With a full path, ffmpeg can't mistake a name like "clip 12:30.mp4" for a network address
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := runFFprobe(path)
	if err != nil {
		return nil, err
	}
	return parseProbe(path, data)
}

// parseProbe turns ffprobe's JSON into a video.
func parseProbe(path string, data []byte) (*video, error) {
	var probe probeOutput
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("couldn't understand ffprobe's output for %s: %w", path, err)
	}

	seconds, err := strconv.ParseFloat(probe.Format.Duration, 64)
	if err != nil {
		return nil, fmt.Errorf("%s doesn't have a duration, so it may not be a video", path)
	}
	size, err := strconv.ParseFloat(probe.Format.Size, 64)
	if err != nil {
		return nil, fmt.Errorf("ffprobe couldn't tell how large %s is", path)
	}

	v := &video{
		path:     path,
		duration: time.Duration(seconds * float64(time.Second)),
		sizeMiB:  size / bytesPerMiB,
		ffmpeg:   ffmpegBuild{version: probe.ProgramVersion.Version, configuration: probe.ProgramVersion.Configuration},
	}
	if v.details, err = readStreamDetails(data); err != nil {
		return nil, err
	}
	for _, stream := range probe.Streams {
		switch stream.CodecType {
		case "video":
			if v.width != 0 {
				continue // a second video stream is usually cover art
			}
			v.width, v.height = stream.Width, stream.Height
			v.fps = parseFrameRate(stream.FrameRate)
			// The two kinds of HDR: PQ (HDR10, Dolby Vision) and HLG
			v.hdr = stream.ColorTransfer == "smpte2084" || stream.ColorTransfer == "arib-std-b67"

			// Phones often store video sideways with a rotation. Old ffmpeg versions report it as a tag.
			rotation, _ := strconv.Atoi(stream.Tags["rotate"])
			for _, sideData := range stream.SideData {
				if sideData.Rotation != nil {
					rotation = int(*sideData.Rotation)
				}
			}
			if turn := rotation % 180; turn == 90 || turn == -90 {
				v.width, v.height = v.height, v.width
			}
		case "audio":
			bitsPerSecond, _ := strconv.ParseFloat(stream.BitRate, 64) // stays 0 when it's missing
			v.audio = append(v.audio, audioTrack{Title: stream.Tags["title"], Kbps: bitsPerSecond / 1000})
		}
	}
	if v.width == 0 {
		return nil, fmt.Errorf("%s doesn't have any video in it", path)
	}
	return v, nil
}

// readStreamDetails lists every field of every stream. Go's maps don't keep their order, so this reads the JSON one piece
// at a time instead.
func readStreamDetails(data []byte) ([]streamDetails, error) {
	var probe struct {
		Streams []json.RawMessage `json:"streams"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, err
	}
	var all []streamDetails
	for _, stream := range probe.Streams {
		var details streamDetails
		decoder := json.NewDecoder(bytes.NewReader(stream))
		if _, err := decoder.Token(); err != nil { // the opening {
			return nil, err
		}
		for decoder.More() {
			name, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				return nil, err
			}
			text := strings.Trim(string(value), `"`)
			if name == "codec_type" {
				details.Kind = text
			}
			if name != "disposition" && name != "tags" { // long, and not about the video's format
				details.Fields = append(details.Fields, fmt.Sprintf("%s: %s", name, text))
			}
		}
		all = append(all, details)
	}
	return all, nil
}

// parseFrameRate rounds ffprobe's fraction to a whole number, e.g. 30 for "30000/1001". It returns 0 for "0/0".
func parseFrameRate(fraction string) int {
	top, bottom, _ := strings.Cut(fraction, "/")
	frames, err1 := strconv.ParseFloat(top, 64)
	seconds, err2 := strconv.ParseFloat(bottom, 64)
	if err1 != nil || err2 != nil || seconds == 0 {
		return 0
	}
	return int(math.Round(frames / seconds))
}

// sourceAudioKbps is the first audio track's bitrate, or 0 for a video without audio.
func (v *video) sourceAudioKbps() float64 {
	if len(v.audio) == 0 {
		return 0
	}
	if v.audio[0].Kbps == 0 {
		return fallbackAudioKbps
	}
	return v.audio[0].Kbps
}

// majorVersion returns ffmpeg's major version. ok is false for nightly builds, which don't have one and are always
// recent, so callers should treat them like the newest version.
func (b ffmpegBuild) majorVersion() (major int, ok bool) {
	number, _, _ := strings.Cut(strings.TrimLeft(b.version, "nN"), ".")
	major, err := strconv.Atoi(number)
	// "N-119043-g1234567" becomes "-119043-g1234567", which isn't a number
	return major, err == nil
}

// atLeast reports whether ffmpeg is this major version or newer.
func (b ffmpegBuild) atLeast(version int) bool {
	major, ok := b.majorVersion()
	return !ok || major >= version
}

// tonemapFilters returns the ffmpeg filters that convert HDR video to SDR, or "" when this ffmpeg can't.
//
// Both versions convert the picture to linear light, squeeze the bright highlights into SDR's range, then convert
// back to standard BT.709 video. The "mobius" curve keeps game footage about as bright as the source, where "hable"
// came out noticeably darker.
func (b ffmpegBuild) tonemapFilters() string {
	// zscale is the usual choice, but it's only there when ffmpeg was built with libzimg. The scale filter treats
	// 203 nits as SDR white, so npl=203 makes both versions look the same.
	if strings.Contains(b.configuration, "--enable-libzimg") {
		return "zscale=npl=203:t=linear,format=pix_fmts=gbrpf32le,zscale=p=bt709," +
			"tonemap=desat=0:tonemap=mobius,zscale=m=bt709:r=tv:t=bt709"
	}
	// ffmpeg 8 taught the built-in scale filter the same conversions, which helps builds like Homebrew's.
	if b.atLeast(8) {
		return "scale=out_primaries=bt709:out_transfer=linear,format=pix_fmts=gbrpf32le," +
			"tonemap=desat=0:tonemap=mobius," +
			"scale=in_primaries=bt709:in_transfer=linear:out_color_matrix=bt709:out_primaries=bt709:out_range=tv:out_transfer=bt709"
	}
	return ""
}
