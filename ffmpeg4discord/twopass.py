"""Compresses a video to a target file size with FFmpeg two-pass encoding."""

import logging
import math
import os
import re
import shlex
import string
import sys
import tempfile
from contextlib import nullcontext
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
from textwrap import dedent
from typing import Callable, Optional

import ffmpeg

# Converts bytes to mebibytes (MiB). macOS Finder shows megabytes (MB), so its sizes look a little larger.
FILE_SIZE_MULT = 1 / 1024**2


# ff4d codec names mapped to ffmpeg encoder names, ordered from most to least compatible.
CODEC_ENCODERS = {
    "x264": "libx264",
    "h264_nvenc": "h264_nvenc",
    "h264_amf": "h264_amf",
    "h264_vaapi": "h264_vaapi",
    "h264_videotoolbox": "h264_videotoolbox",
    "x265": "libx265",
    "hevc_nvenc": "hevc_nvenc",
    "hevc_amf": "hevc_amf",
    "hevc_videotoolbox": "hevc_videotoolbox",
    "vp9": "libvpx-vp9",
    "av1": "libaom-av1",
    "av1_nvenc": "av1_nvenc",
    "av1_amf": "av1_amf",
    "av1_vaapi": "av1_vaapi",
}

# No hevc_vaapi: with Mesa's AMD driver (seen with Mesa 26.2 on an RX 9070 XT), the PPS ffmpeg puts in the MP4
# header has a different initial QP than the one the driver writes into the stream. The hvc1 tag that Apple
# players need drops the in-stream copy, so every frame decodes with the wrong QP.
VAAPI_CODECS = {"h264_vaapi", "av1_vaapi"}

# Hardware encoders ignore ffmpeg's two-pass stats file, so ff4d encodes them in a single pass.
HARDWARE_CODECS = {
    "h264_nvenc",
    "hevc_nvenc",
    "av1_nvenc",
    "h264_amf",
    "hevc_amf",
    "av1_amf",
    "h264_videotoolbox",
    "hevc_videotoolbox",
} | VAAPI_CODECS

# The one `sys.platform` each OS-specific codec is offered on. AMF also runs on Linux, but only with AMD's
# separate AMF runtime installed, so Linux users get VA-API instead.
CODEC_PLATFORMS = {
    "h264_videotoolbox": "darwin",
    "hevc_videotoolbox": "darwin",
    "h264_amf": "win32",
    "hevc_amf": "win32",
    "av1_amf": "win32",
    **{codec: "linux" for codec in VAAPI_CODECS},
}

# Characters that cmd and PowerShell both leave alone, so an argument made only of these needs no quotes.
WINDOWS_SAFE_CHARS = set(string.ascii_letters + string.digits + "-_./\\:=+")

# The audio bitrate in bits per second to use when the input doesn't report one. It matches the -a default.
FALLBACK_AUDIO_BR = 96_000

# ffprobe `color_transfer` values that mean the video is HDR: PQ (HDR10, Dolby Vision) and HLG.
HDR_TRANSFERS = {"smpte2084", "arib-std-b67"}


def red(text: str) -> str:
    """Remove the source-code indentation from a multi-line message and color it red for the terminal."""
    return "\033[31m" + dedent(text).strip() + "\033[0m"


def available_codecs() -> list[str]:
    """Return the codecs from `CODEC_ENCODERS` that this operating system can use.

    Codecs in `CODEC_PLATFORMS` are hidden on other systems. The GPU itself isn't checked, because we
    can't cheaply tell whether one is present; `run_pass` explains that failure if it happens.
    """

    return [c for c in CODEC_ENCODERS if CODEC_PLATFORMS.get(c, sys.platform) == sys.platform]


def ffmpeg_major_version(probe: dict) -> Optional[int]:
    """Return ffmpeg's major version from the `-show_program_version` section of the probe.

    That reports ffprobe's version, but ffmpeg and ffprobe ship together in every packaging we
    support, so they agree in practice. Version strings vary by build ("9.0.1", "n7.1",
    "4.4.2-0ubuntu0.22.04.1"), so we only take the leading number. Returns None when it can't be
    read, which happens with git/nightly builds ("N-119043-g1234567"). Those are always recent.
    """

    version = probe.get("program_version", {}).get("version", "")

    try:
        return int(version.split(".")[0].lstrip("nN"))
    except ValueError:
        return None


def fps_mode_flag(probe: dict) -> str:
    """Return the frame rate flag name this system's ffmpeg understands.

    ffmpeg 5.0 replaced `-vsync` with `-fps_mode`, and 9.0 removed `-vsync` entirely. We assume the
    modern flag when the version can't be read, because those are newer nightly builds.
    """

    major = ffmpeg_major_version(probe)
    return "fps_mode" if major is None or major >= 5 else "vsync"


def tonemap_filters(probe: dict) -> Optional[list[tuple[str, dict]]]:
    """Return the filters that convert HDR video to SDR, as (filter name, options) pairs.

    Both chains convert the picture to linear light, squeeze the bright HDR highlights into SDR's
    range with the `mobius` curve, then convert back to standard BT.709 video. `mobius` keeps game
    footage about as bright as the source, where `hable` came out noticeably darker. They differ in
    which filter does the color math:

    - `zscale` is the usual choice, but it only exists when ffmpeg was built with libzimg. The
      probe's `configuration` string lists the build flags, so checking it costs nothing.
    - ffmpeg 8.0 taught the built-in `scale` filter the same color conversions, so it works as a
      fallback on builds without `zscale` (like Homebrew's). It treats 203 nits as SDR white, so
      the `zscale` chain sets `npl=203` to make both chains look the same.

    Returns None when neither is available.
    """

    configuration = probe.get("program_version", {}).get("configuration", "")
    tonemap = ("tonemap", {"tonemap": "mobius", "desat": 0})

    if "--enable-libzimg" in configuration:
        return [
            ("zscale", {"t": "linear", "npl": 203}),
            ("format", {"pix_fmts": "gbrpf32le"}),
            ("zscale", {"p": "bt709"}),
            tonemap,
            ("zscale", {"t": "bt709", "m": "bt709", "r": "tv"}),
        ]

    major = ffmpeg_major_version(probe)
    if major is None or major >= 8:
        return [
            ("scale", {"out_transfer": "linear", "out_primaries": "bt709"}),
            ("format", {"pix_fmts": "gbrpf32le"}),
            tonemap,
            (
                "scale",
                {
                    "in_transfer": "linear",
                    "in_primaries": "bt709",
                    "out_transfer": "bt709",
                    "out_primaries": "bt709",
                    "out_color_matrix": "bt709",
                    "out_range": "tv",
                },
            ),
        ]

    return None


def command_for_display(ffoutput) -> str:
    """Turn one encoding pass into a command the user can paste into their terminal.

    Pass 1 sends its output to `pipe:` and throws it away, so we show the null device a person would type instead.
    """
    # compile() can contain Path objects, so stringify each argument.
    args = [str(arg) for arg in ffoutput.compile()]
    if args[-1] == "pipe:":
        args[-1] = "NUL" if sys.platform == "win32" else "/dev/null"

    if sys.platform != "win32":
        return shlex.join(args)

    # shlex quotes with single quotes, which cmd doesn't understand. Double quotes work in cmd and PowerShell.
    return " ".join(
        arg if arg and set(arg) <= WINDOWS_SAFE_CHARS else '"' + arg.replace('"', '\\"') + '"' for arg in args
    )


def run_pass(ffoutput, pass_name: str, hint: str = "", **run_kwargs):
    """Run a single encoding pass, replacing ffmpeg-python's detail-free exception with a useful one.

    ffmpeg-python raises `Error("ffmpeg error (see stderr output for detail)")`, which tells the user
    nothing. ffmpeg has already printed the real reason to the terminal, so we say where to look and
    include the command we ran. `hint` adds a suggestion to the message, e.g. for hardware encoders.
    """

    try:
        return ffoutput.run(**run_kwargs)
    except ffmpeg.Error as exc:
        # The hint is one line, so it can sit in the template without breaking dedent. strip() drops it when empty.
        raise RuntimeError(
            red(
                f"""
                FFmpeg failed during the {pass_name} pass.

                Look for FFmpeg's error message printed above this traceback -- it names the actual
                problem (an unsupported option, a bad filter, a missing encoder, etc.).

                The command that failed was:
                {command_for_display(ffoutput)}

                {hint}
                """
            )
        ) from exc


# Second-pass options for each codec, added by `_generate_params()`.
CODEC_OVERRIDES = {
    "x264": {"c:a": "aac"},
    "x265": {"tag:v": "hvc1", "c:a": "aac"},
    "h264_videotoolbox": {"c:a": "aac"},
    "hevc_videotoolbox": {"tag:v": "hvc1", "c:a": "aac"},
    "vp9": {"c:a": "libopus", "row-mt": 1, "cpu-used": 5, "deadline": "good"},
    "av1": {"tag:v": "av01", "c:a": "libopus", "row-mt": 1, "cpu-used": 8},
    # A size-capped clip is short on bits, so these favor quality over encode speed. ffmpeg already picks
    # peak-constrained VBR because -maxrate is set.
    "h264_nvenc": {"c:a": "aac", "preset": "p7"},
    "hevc_nvenc": {"tag:v": "hvc1", "c:a": "aac", "preset": "p7"},
    "av1_nvenc": {"tag:v": "av01", "c:a": "libopus", "preset": "p7"},
    "h264_amf": {"c:a": "aac", "quality": "quality"},
    "hevc_amf": {"tag:v": "hvc1", "c:a": "aac", "quality": "quality"},
    "av1_amf": {"tag:v": "av01", "c:a": "libopus", "quality": "high_quality"},
    "h264_vaapi": {"c:a": "aac", "rc_mode": "VBR"},
    "av1_vaapi": {"tag:v": "av01", "c:a": "libopus", "rc_mode": "VBR"},
}


@dataclass
class EncodeSettings:
    """
    What the user asked for. The CLI builds one from its flags and the web UI builds one from its form.

    Attributes:
        target_filesize (float): Desired output size in MiB.
        output (Path): The output file, or a folder to save a generated file name in.
        start (str): Where the clip starts: a timestamp, seconds, or a percentage, e.g. "00:00:10.5", "90", or "75%".
        end (str): Where the clip stops, in the same formats. None means the end of the video.
        filename_times (bool): Read the start and end from the file name instead, e.g. "000010-000030.mp4".
        audio_br (float): Audio bitrate in kbps. None means the input's audio bitrate.
        codec (str): A key of `CODEC_ENCODERS`, e.g. "x264".
        crop (str): x offset, y offset, width, and height joined by x, e.g. "255x0x1410x1080".
        resolution (str): Output width and height, a height, or a percentage of the height, e.g. "1280x720",
            "720", or "50%". The last two keep the aspect ratio.
        framerate (int): Output frames per second. None keeps the input's frame rate.
        no_audio (bool): Leave audio out of the output.
        amix (bool): Mix the selected audio tracks into one.
        amix_normalize (bool): Even out the volume while mixing.
        astreams (list[int]): The 0-based audio tracks to use. None means all of them.
        verbose (bool): Show ffmpeg's detailed logging.
    """

    target_filesize: float
    output: Path = Path()
    start: Optional[str] = None
    end: Optional[str] = None
    filename_times: bool = False
    audio_br: Optional[float] = None
    codec: str = "x264"
    crop: str = ""
    resolution: str = ""
    framerate: Optional[int] = None
    no_audio: bool = False
    amix: bool = False
    amix_normalize: bool = False
    astreams: Optional[list[int]] = None
    verbose: bool = False


@dataclass
class EncodeResult:
    """What one call to `TwoPass.run()` produced."""

    output_filename: str
    output_filesize: float  # in MiB, or 0 for a dry run
    commands: list[str]  # the ffmpeg commands, for showing to the user


class TwoPass:
    """
    Encodes a video to a target file size with ffmpeg's two-pass encoding.

    A TwoPass reads the input with ffprobe once and keeps what it learns, like the duration and audio tracks.
    Each call to `run()` takes the `EncodeSettings` to encode with, so one TwoPass can run many encodes.

    Two-Pass encoding documentation: https://trac.ffmpeg.org/wiki/Encode/H.264#twopass

    Attributes:
        filename (Path): The input video.
        probe (dict): ffprobe's output for the input.
        duration (float): The input's length in seconds.
        input_filesize (float): The input's size in MiB.
        width (int): The input's width as ffmpeg's filters see it, after any rotation. None without video.
        height (int): The input's height, the same way.
        ratio (float): The input's width divided by its height.
        init_framerate (int): The input's frames per second, rounded.
        audio_streams (list[dict]): The probe's audio streams, in order.
        source_audio_br (float): The first audio track's bitrate in bits per second, or None without audio.
        video_stream (dict): The probe's video stream.
        tonemap (list): The HDR-to-SDR filters for an HDR input, or None.
    """

    def __init__(self, filename: Path) -> None:
        self.filename = filename
        self.width = None
        self.height = None
        self.ratio = None
        self.init_framerate = None
        self.audio_streams = []
        self.video_stream = None
        self.tonemap = None

        # `show_program_version` adds the ffmpeg version to the probe output, which fps_mode_flag() needs.
        self.probe = ffmpeg.probe(filename=filename, show_program_version=None)
        self._process_probe()

    def _parse_streams(self):
        """Helper to parse video and audio streams from the probe output."""

        for stream in self.probe["streams"]:
            codec_type = stream["codec_type"]
            if codec_type == "video":
                self.video_stream = stream
                self.width, self.height = stream["width"], stream["height"]
                # Phones often store video sideways with a rotation tag, and ffmpeg's filters see the rotated size.
                rotation = int(stream.get("tags", {}).get("rotate", 0))
                for data in stream.get("side_data_list", []):
                    rotation = int(data.get("rotation", rotation))
                if rotation % 180 == 90:
                    self.width, self.height = self.height, self.width
                self.ratio = self.width / self.height
                framerate_ratio: str = stream.get("r_frame_rate")
                self.init_framerate = round(int(framerate_ratio.split("/")[0]) / int(framerate_ratio.split("/")[1]))
            elif codec_type == "audio":
                self.audio_streams.append(stream)

    def _process_probe(self):
        """
        Processes the ffmpeg probe output to set the duration, size, ratio, framerate, and audio bitrate attributes.
        """
        self.duration = float(self.probe["format"]["duration"])
        # in mebibytes (MiB, 1 MiB = 1,048,576 bytes), like the target size
        self.input_filesize = float(self.probe["format"]["size"]) * FILE_SIZE_MULT

        self._parse_streams()

        self.source_audio_br = None
        if self.audio_streams:
            # MKV files, like OBS recordings, don't report a bitrate for each stream
            self.source_audio_br = float(self.audio_streams[0].get("bit_rate", FALLBACK_AUDIO_BR))
        else:
            logging.warning("No audio stream found in the media file.")

        self._check_hdr()

    def _check_hdr(self):
        """Pick a tone-mapping filter chain when the source is HDR, or warn if ffmpeg can't do it."""

        if not self.video_stream or self.video_stream.get("color_transfer") not in HDR_TRANSFERS:
            return

        self.tonemap = tonemap_filters(self.probe)
        if not self.tonemap:
            logging.warning(
                red(
                    """
                    This video is HDR, but your ffmpeg can't convert it to SDR. It needs ffmpeg 8.0
                    or newer, or a build with zscale (libzimg). The output may look washed out.
                    """
                )
            )

    def clip_times(self, settings: EncodeSettings) -> tuple[float, float]:
        """
        Returns where the clip starts and ends, in seconds.

        The times come from the file name when `settings.filename_times` is set, otherwise from `settings.start`
        and `settings.end`. Without either, the clip is the whole video.
        """
        if settings.filename_times:
            start, end = self._times_from_file_name()
        else:
            start = parse_time(settings.start or "0", self.duration)
            end = parse_time(settings.end, self.duration) if settings.end else self.duration

        if end <= start:
            raise ValueError(
                red(
                    f"""
                    Time Paradox?

                    Something is wrong with your clipping times. Use this
                    information to further diagnose the problem:

                    - Your video is {seconds_to_timestamp(self.duration)} long
                    - Your clipping times are {seconds_to_timestamp(start)} to {seconds_to_timestamp(end)}
                    """
                )
            )

        return start, end

    def _times_from_file_name(self) -> tuple[float, float]:
        """
        Reads the start and optional end time from a file name like "HHMMSS.mp4" or "HHMMSS-HHMMSS.mp4".

        Without an end time, the clip runs to the end of the video. A name in neither format gets the whole video.
        """
        fname = self.filename.name

        try:
            start = seconds_from_ts_string(f"{fname[0:2]}:{fname[2:4]}:{fname[4:6]}")
        except ValueError:
            logging.warning("Warning: Invalid time format in filename. Defaulting to full duration.")
            return 0.0, self.duration

        # Check if there is an additional six digits for end time
        if len(fname) > 6 and fname[7:13].isdigit():
            return start, seconds_from_ts_string(f"{fname[7:9]}:{fname[9:11]}:{fname[11:13]}")

        return start, self.duration

    def _audio_bitrate(self, settings: EncodeSettings) -> Optional[float]:
        """The audio bitrate to encode with, in bits per second."""
        return settings.audio_br * 1000 if settings.audio_br else self.source_audio_br

    def _generate_params(self, settings: EncodeSettings, bitrate_targets: dict) -> dict:
        """
        Create params for the ffmpeg.output() function
        :param settings: the encode's settings
        :param bitrate_targets: the video bitrate flags from `_bitrate_targets()`
        :return: dictionary containing parameters for ffmpeg's first and second pass.
        """

        codec = settings.codec
        params = {
            "pass1": {
                "pass": 1,
                "f": "null",
                fps_mode_flag(self.probe): "cfr",  # force CFR; flag name varies by ffmpeg version
                "c:v": CODEC_ENCODERS.get(codec, codec),
                "pix_fmt": "yuv420p",
            },
            "pass2": {
                "pass": 2,
                # the same frame timing as pass 1, so pass 2 sees the frames pass 1's stats describe
                fps_mode_flag(self.probe): "cfr",
                "b:a": self._audio_bitrate(settings),
                "c:v": CODEC_ENCODERS.get(codec, codec),
                # 8-bit 4:2:0 is the only format browsers, phones, and Discord's player reliably decode
                "pix_fmt": "yuv420p",
                "ac": 2,  # downmix to stereo b/c current audio compression technique doesn't like 5.1 channel tracks
                "map_chapters": -1,  # remove chapters from output files, as it messes up total video length
            },
        }

        # Tone-mapped video is SDR now. Without these, ffmpeg copies the source's HDR labels.
        if self.tonemap:
            params["pass2"].update({"color_primaries": "bt709", "color_trc": "bt709", "colorspace": "bt709"})

        # assign the output framerate
        if settings.framerate:
            if settings.framerate < self.init_framerate:
                params["pass1"]["r"] = settings.framerate
                params["pass2"]["r"] = settings.framerate
            else:
                logging.warning(
                    red(
                        f"""
                        Desired framerate ({settings.framerate}) is more than original framerate ({self.init_framerate}).
                        Keeping the original framerate...
                        """
                    )
                )

        # add in configurations specific to the codec
        if codec == "x265":
            # two pass is different for x265
            _ = params["pass1"].pop("pass")
            _ = params["pass2"].pop("pass")
            params["pass1"]["x265-params"] = "pass=1"
            params["pass2"]["x265-params"] = "pass=2"
        elif codec in HARDWARE_CODECS:
            # single pass: without -pass 2, ffmpeg won't look for a stats file that was never written
            _ = params["pass1"].pop("pass")
            _ = params["pass2"].pop("pass")

        params["pass2"].update(CODEC_OVERRIDES.get(codec, {}))
        # ffmpeg 4.3 named NVENC's presets p1-p7, and the major version can't tell 4.3 from 4.2, so 4.x keeps its default
        major = ffmpeg_major_version(self.probe)
        if "nvenc" in codec and major is not None and major < 5:
            del params["pass2"]["preset"]
        if codec in VAAPI_CODECS:
            del params["pass2"]["pix_fmt"]  # run() uploads nv12, which is also 8-bit 4:2:0

        # MP4 only (same rule as `_output_filename()`): move the index to the front so a linked video starts playing sooner
        if "vp9" not in codec:
            params["pass2"]["movflags"] = "+faststart"

        # Apply bitrate targets to both passes
        for pass_params in params.values():
            pass_params.update(**bitrate_targets)

        return params

    @staticmethod
    def _with_pass_log(pass_params: dict, codec: str, log_dir: str) -> dict:
        """A copy of one pass's params that writes the two-pass stats to `log_dir` instead of the working directory."""
        if codec in HARDWARE_CODECS:
            return pass_params  # single pass, so there are no stats
        if codec == "x265":
            # x265 ignores -passlogfile. ffmpeg splits x265-params on ":" and treats ' and \ as quoting,
            # so those need a backslash in front, e.g. the colon in a Windows drive letter.
            stats = re.sub(r"([\\':])", r"\\\1", Path(log_dir, "x265_2pass.log").as_posix())
            return {**pass_params, "x265-params": f"{pass_params['x265-params']}:stats={stats}"}
        return {**pass_params, "passlogfile": str(Path(log_dir, "ffmpeg2pass"))}

    def _bitrate_targets(self, settings: EncodeSettings, length: float) -> dict:
        """Compute the video bitrate flags that fit `settings.target_filesize` into a `length`-second clip."""

        # No audio track is written with --no-audio or without an audio stream, so neither takes any of the budget.
        audio_bps = self._audio_bitrate(settings)
        audio_kbps = 0 if settings.no_audio or not self.audio_streams or not audio_bps else audio_bps / 1000
        br = math.floor((settings.target_filesize * 8192) / length - audio_kbps) * 1000

        # Long clips with small targets can leave nothing for video after audio is subtracted.
        if br <= 0:
            raise ValueError(
                f"Target file size of {settings.target_filesize:.2f} MiB is too small for a {length:g}-second clip "
                f"with {audio_kbps:g} kbps audio: there is no bitrate left for video. "
                "Try a larger target size (File Size, or -s), a shorter clip, a lower audio bitrate "
                "(Audio Bitrate, or -a), or no audio (turn off Include Audio, or -an)."
            )

        return {
            "b:v": br,
            "minrate": br * 0.5,
            "maxrate": br * 1.45,
            "bufsize": br * 2,
        }

    def _scale_size(self, settings: EncodeSettings) -> tuple[int, int]:
        """
        The width and height for ffmpeg's scale filter from `settings.resolution`: "1280x720", "720", or "50%".
        A height or percentage gives a width of -2, which tells ffmpeg to keep the aspect ratio with an even width.
        """
        resolution = str(settings.resolution)  # a config file can give a number, e.g. "resolution": 720
        if size := re.fullmatch(r"(\d+)x(\d+)", resolution):
            return int(size[1]), int(size[2])
        if re.fullmatch(r"\d+", resolution) and int(resolution) > 0:
            return -2, int(resolution)
        if (percent := re.fullmatch(r"(\d+(?:\.\d+)?)%", resolution)) and float(percent[1]) > 0:
            # a percentage of the cropped height, or the input's height without a crop, rounded to an even number
            base = int(settings.crop.split("x")[3]) if settings.crop else self.height
            return -2, max(2, round(base * float(percent[1]) / 200) * 2)
        raise ValueError(
            f"Invalid Resolution (-r) {resolution!r}. Use width x height, a height, or a percentage of the height, "
            "e.g. 1280x720, 720, or 50%."
        )

    def _check_video_size(self, settings: EncodeSettings) -> None:
        """Raise a ValueError for a crop or resolution that ffmpeg would reject or quietly change."""

        if settings.crop:
            x, y, crop_width, crop_height = (int(n) for n in settings.crop.split("x"))
            # ffmpeg doesn't fail here. It quietly moves the crop inside the frame, which isn't what was asked for.
            if self.width and (x + crop_width > self.width or y + crop_height > self.height):
                raise ValueError(
                    f"The Crop (-x) {settings.crop} goes past the edge of the {self.width}x{self.height} video. "
                    f"Keep x offset + width at most {self.width} and y offset + height at most {self.height}."
                )

        if settings.resolution:
            self._scale_size(settings)  # raises for a Resolution in the wrong format

        # x264 and x265 only encode even sizes. The output size is the resolution, or the crop without one.
        if settings.codec not in ("x264", "x265"):
            return
        if settings.resolution:
            width, height = self._scale_size(settings)
            if width % 2 or height % 2:  # -2, the width ffmpeg picks, is even
                raise ValueError(
                    f"{settings.codec} needs an even width and height, but the Resolution (-r) is "
                    f"{settings.resolution}. Use even numbers, e.g. 1280x720 or 720."
                )
        elif settings.crop and (crop_width % 2 or crop_height % 2):
            raise ValueError(
                f"{settings.codec} needs an even width and height, but the Crop (-x) is {crop_width}x{crop_height}. "
                "Use an even crop width and height, or set an even Resolution (-r)."
            )

    def _check_audio_tracks(self, settings: EncodeSettings) -> None:
        """Raise a ValueError for an --astreams number that doesn't match an audio track in the file."""

        # --no-audio drops every track, so the numbers don't matter.
        if settings.no_audio or not settings.astreams:
            return
        count = len(self.audio_streams)
        for i in settings.astreams:
            if i >= count:
                if count == 0:
                    tracks = "This file has no audio tracks."
                elif count == 1:
                    tracks = "This file has 1 audio track, numbered 0."
                else:
                    tracks = f"This file has {count} audio tracks, numbered 0 to {count - 1}."
                raise ValueError(f"Audio track {i} doesn't exist. {tracks}")

    def _output_filename(self, settings: EncodeSettings) -> str:
        """
        Returns the file to write. A folder gets a generated name, and a file name's extension is fixed to match the codec.
        """
        ext = ".webm" if "vp9" in settings.codec else ".mp4"
        output = settings.output.resolve()

        if output.is_dir():
            name = "small_" + self.filename.stem.replace(" ", "_") + f"_{settings.codec}"
            return str(output / (name + datetime.strftime(datetime.now(), f"_%Y%m%d%H%M%S{ext}")))

        if output.suffix != ext:
            logging.warning(
                red(
                    f"""
                    You specified {settings.codec}, but your output file name ends with {output.suffix}.
                    I've corrected this.
                    """
                )
            )
            output = output.with_suffix(ext)

        return str(output)

    def _apply_video_filters(self, video, settings: EncodeSettings):
        """
        Function to apply the crop and resolution parameters to a video object
        :param video: the ffmpeg video object from the Class's input video file
        :param settings: the encode's settings
        :return: the video object after it has been cropped or resized
        """

        ratio = self.ratio
        if settings.crop:
            crop = settings.crop.split("x")
            video = video.crop(x=crop[0], y=crop[1], width=crop[2], height=crop[3])
            ratio = int(crop[2]) / int(crop[3])

        if settings.resolution:
            width, height = self._scale_size(settings)
            video = video.filter("scale", width, height)

            # A height or percentage (width -2) always keeps the aspect ratio
            if width != -2 and ratio != width / height:
                logging.warning(
                    red(
                        """
                        Your output resolution's aspect ratio does not match the
                        input resolution's or your cropped resolution's aspect ratio.
                        """
                    )
                )

        # Tone map last, so a smaller --resolution means fewer pixels to process.
        for name, options in self.tonemap or []:
            video = video.filter(name, **options)

        return video

    def _apply_audio_filters(self, ffinput, settings: EncodeSettings):
        """Select and/or mix audio streams.

        Selection is controlled by `settings.astreams` (0-based *audio stream order*, not ffprobe index).
        - If `settings.astreams` is None: select all (historical behavior).
        - If `settings.astreams` is []: select none.
        - If `settings.amix` is True: merge the selected streams.
        - If `settings.amix` is False: pick the first selected stream.
        """

        if not self.audio_streams:
            return None

        if settings.astreams is None:
            selected_positions = list(range(len(self.audio_streams)))
        else:
            selected_positions = settings.astreams  # run() already checked that each one is a real track

        if not selected_positions:
            return None

        # The bitrate budget covers one audio track, so without mixing we keep only the first selected one.
        # (`ffinput.audio` would map every track and push the output over the target size.)
        if not settings.amix:
            return ffinput[f"a:{selected_positions[0]}"]

        to_merge = [ffinput[f"a:{i}"] for i in selected_positions]
        return ffmpeg.filter(
            to_merge,
            "amix",
            normalize=int(settings.amix_normalize),
            inputs=len(selected_positions),
        )

    def run(
        self,
        settings: EncodeSettings,
        dry_run: bool = False,
        on_pass: Optional[Callable[[str, Path], None]] = None,
        log_dir: Optional[str] = None,
        reuse_first_pass: bool = False,
    ) -> EncodeResult:
        """
        Perform the CPU-intensive encoding job
        :param settings: what to encode and how
        :param dry_run: build the ffmpeg commands without running them
        :param on_pass: called with the pass name ("first", "second", or "single") and a file that ffmpeg writes
            its progress to, just before each pass starts. The web UI uses it for its progress bar.
        :param log_dir: the folder for the two-pass stats and progress files. Without one, run() makes a temp folder
            and deletes it when the encode ends.
        :param reuse_first_pass: skip the first pass and use the stats an earlier run() left in `log_dir`. Only do this
            when nothing but `settings.target_filesize` has changed, since the stats don't depend on the bitrate.
        :return: the output file, its size, and the ffmpeg commands
        """

        # The file size comparison uses mebibytes (MiB, 1 MiB = 1,048,576 bytes).
        if settings.target_filesize > self.input_filesize:
            raise ValueError(
                f"Your target file size is larger than the input file.\n"
                f"Input file size (in MiB):\t{self.input_filesize:.2f} MiB\n"
                f"Target file size (in MiB):\t{settings.target_filesize:.2f} MiB\n"
                "Note: File size is calculated in MiB (1 MiB = 1,048,576 bytes). "
                "macOS Finder uses MB (1 MB = 1,000,000 bytes), which may differ."
            )

        start, end = self.clip_times(settings)
        self._check_video_size(settings)
        self._check_audio_tracks(settings)
        output_filename = self._output_filename(settings)
        # Compare the files, not their names: on Windows and macOS, CLIP.mp4 and clip.mp4 are the same file
        if os.path.exists(output_filename) and os.path.samefile(self.filename, output_filename):
            raise ValueError(
                "The output (Output Folder/File, or -o) is the input video itself. "
                "Pick another name, so the original isn't lost."
            )
        params = self._generate_params(settings, self._bitrate_targets(settings, end - start))

        # separate streams from ffinput
        ffinput = ffmpeg.input(self.filename, ss=seconds_to_timestamp(start), to=seconds_to_timestamp(end))
        video = self._apply_video_filters(ffinput.video, settings)
        vaapi = settings.codec in VAAPI_CODECS
        if vaapi:
            # VA-API encoders only take frames already on the GPU. The filters before this still run on the CPU.
            video = video.filter("format", "nv12").filter("hwupload")
        audio = self._apply_audio_filters(ffinput, settings)

        # Set our logging level. We use "error" rather than "quiet" so that ffmpeg's own failure
        # messages reach the user; "-stats" still prints the progress line either way.
        loglevel = "verbose" if settings.verbose else "error"

        hardware = settings.codec in HARDWARE_CODECS
        hint = (
            f"{settings.codec} is a hardware encoder and needs matching hardware and drivers. "
            "If yours doesn't have it, try a software codec like x264 (-c x264)."
            if hardware
            else ""
        )
        if vaapi:
            hint += " VA-API also needs a driver that can encode this codec; `vainfo` lists the ones yours can."

        output_streams = [video, audio] if audio and not settings.no_audio else [video]

        def build_passes(pass1: dict, pass2: dict) -> tuple:
            """The first and second pass. The first is None for hardware encoders, which can't use its stats."""
            first = None if hardware else ffmpeg.output(video, "pipe:", **pass1)
            second = ffmpeg.output(*output_streams, output_filename, **pass2)
            if vaapi:
                # no device path, so ffmpeg finds a working VA-API device itself; `hwupload` uploads to it
                second = second.global_args("-init_hw_device", "vaapi=va", "-filter_hw_device", "va")
            return first, second

        # The commands for the user leave out ff4d's logging flags and the temp stats folder, which is deleted after
        # the encode. Without that folder, ffmpeg keeps its stats in the working directory, so a copied command works.
        commands = [command_for_display(p) for p in build_passes(params["pass1"], params["pass2"]) if p is not None]
        if dry_run:
            return EncodeResult(output_filename, 0, commands)

        # Without a folder from the caller, a new temp folder for each encode, so two encodes at once can't share stats
        if log_dir:
            folder = nullcontext(log_dir)  # the caller deletes it
        else:
            folder = tempfile.TemporaryDirectory(prefix="ff4d-", ignore_cleanup_errors=True)
        with folder as log_dir:
            first_pass, second_pass = build_passes(
                self._with_pass_log(params["pass1"], settings.codec, log_dir),
                self._with_pass_log(params["pass2"], settings.codec, log_dir),
            )

            def with_logging(ffoutput, pass_name: str):
                """Adds ff4d's logging flags, plus a -progress file when `on_pass` is watching."""
                args = ["-loglevel", loglevel, "-stats"]
                if on_pass:
                    progress_file = Path(log_dir, f"{pass_name}-progress.txt")
                    progress_file.unlink(missing_ok=True)  # a retry's progress shouldn't start with the last one's
                    args += ["-progress", str(progress_file)]
                    on_pass(pass_name, progress_file)
                return ffoutput.global_args(*args)

            if first_pass is not None and reuse_first_pass:
                print("Reusing the first pass's stats")
            elif first_pass is not None:
                print("Performing first pass")
                run_pass(with_logging(first_pass, "first"), "first", capture_stdout=True)

            print("Performing single pass (hardware encoder)" if hardware else "\nPerforming second pass")
            pass_name = "single" if hardware else "second"
            run_pass(with_logging(second_pass, pass_name), pass_name, hint=hint, overwrite_output=True)

        return EncodeResult(output_filename, os.path.getsize(output_filename) * FILE_SIZE_MULT, commands)


def seconds_from_ts_string(ts_string: str) -> float:
    """
    Convert "HH:MM:SS", "MM:SS", or plain seconds, each with optional decimals like "01:30.250", into seconds.
    """
    parts = ts_string.strip().split(":")
    try:
        numbers = [float(part) for part in parts]
    except ValueError:
        numbers = []

    if not 1 <= len(numbers) <= 3 or any(n < 0 or not math.isfinite(n) for n in numbers):
        raise ValueError(f"Invalid time '{ts_string}'. Use HH:MM:SS, MM:SS, or seconds, e.g. 00:01:30.250 or 90.25.")

    seconds = 0.0
    for number in numbers:
        seconds = seconds * 60 + number
    return seconds


def parse_time(value: str, duration: float) -> float:
    """
    Convert a timestamp, seconds, or a percentage of a `duration`-second video into seconds,
    e.g. "00:01:30", "90", or "75%".
    """
    if not value.endswith("%"):
        return seconds_from_ts_string(value)

    try:
        percent = float(value[:-1])
    except ValueError as e:
        raise ValueError(f"Invalid percentage '{value}'. Use a number followed by %, e.g. 75%.") from e

    if not 0 <= percent <= 100:
        raise ValueError(f"Invalid percentage '{value}'. It must be between 0% and 100%.")

    # Round to whole milliseconds, like the timestamps ffmpeg is given.
    return round(duration * percent / 100, 3)


def seconds_to_timestamp(seconds: float) -> str:
    """
    Convert seconds into an "HH:MM:SS" string, adding ".mmm" when there are milliseconds.
    """
    # Work in whole milliseconds so float noise like 1.9999999 doesn't turn into "00:00:01.1000".
    ms = round(seconds * 1000)
    hours, ms = divmod(ms, 3_600_000)
    minutes, ms = divmod(ms, 60_000)
    secs, ms = divmod(ms, 1000)

    timestamp = f"{hours:02d}:{minutes:02d}:{secs:02d}"
    return f"{timestamp}.{ms:03d}" if ms else timestamp
