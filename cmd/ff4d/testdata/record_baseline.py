"""
Saves the ffmpeg commands the Python version of ff4d builds, so the Go version can be tested against them.

Run it from the repo root with `uv run python cmd/ff4d/testdata/record_baseline.py`. It only works while the Python
code is still in this branch. No video is read or encoded: each case uses made-up ffprobe output from VIDEOS.
"""

import json
import logging
from copy import deepcopy
from pathlib import Path

from ffmpeg4discord import twopass
from ffmpeg4discord.twopass import CODEC_ENCODERS, EncodeSettings, TwoPass

FOLDER = Path(__file__).parent / "baseline"

ZSCALE = "--enable-gpl --enable-libx264 --enable-libzimg"
NO_ZSCALE = "--enable-gpl --enable-libx264"


def video_stream(width=1920, height=1080, fps="60/1", **extra) -> dict:
    return {"codec_type": "video", "width": width, "height": height, "r_frame_rate": fps, **extra}


def audio_stream(**extra) -> dict:
    return {"codec_type": "audio", "r_frame_rate": "0/0", **extra}


def video(*streams: dict, duration="120.000000", size="750000000") -> dict:
    """ffprobe's output for one file, with only the fields ff4d reads. The numbers in quotes are quoted by ffprobe too."""
    streams = [{"index": i, **stream} for i, stream in enumerate(streams)]
    return {"streams": streams, "format": {"duration": duration, "size": size}}


AAC = audio_stream(bit_rate="196897")
SIDEWAYS = {"side_data_list": [{"side_data_type": "Display Matrix", "rotation": -90}]}

VIDEOS = {
    "game clip": video(video_stream(), AAC),
    "game clip, 2 audio tracks": video(video_stream(), AAC, audio_stream(bit_rate="128000")),
    "game clip, no audio": video(video_stream()),
    "game clip, HDR10": video(video_stream(2560, 1440, color_transfer="smpte2084"), AAC),
    "game clip, HLG": video(video_stream(color_transfer="arib-std-b67"), AAC),
    "ultrawide": video(video_stream(3440, 1440), AAC),
    "OBS recording, 3 audio tracks": video(
        video_stream(), *[audio_stream(tags={"title": title}) for title in ("Desktop", "Mic", "Discord")]
    ),
    "phone video, sideways": video(video_stream(fps="30000/1001", **SIDEWAYS), AAC),
    "phone video, sideways, old ffmpeg": video(video_stream(fps="30/1", tags={"rotate": "90"}), AAC),
    "phone video, upside down": video(
        video_stream(fps="30/1", side_data_list=[{"side_data_type": "Display Matrix", "rotation": 180}]), AAC
    ),
    "odd length": video(video_stream(), AAC, duration="90.316567"),
}

# Cases use "game clip", "clip.mp4", ffmpeg 9 without zscale, and a 10 MiB target unless they say otherwise.
CASES = {
    "codecs": {codec: {"codec": codec} for codec in CODEC_ENCODERS},
    "size": {
        "half a megabyte": {"target_filesize": 9.5},
        "video bitrate rounds down": {"target_filesize": 7.77},
        "low audio bitrate": {"audio_br": 48},
        "fractional audio bitrate": {"audio_br": 64.5},
        "audio bitrate from the video": {"audio_br": None},
        "no audio frees up its bitrate": {"no_audio": True},
    },
    "trim": {
        "whole video": {"start": None, "end": None},
        "start only": {"start": "00:01:30", "end": None},
        "end only": {"start": None, "end": "00:00:20"},
        "minutes and seconds": {"start": "01:05", "end": "01:25"},
        "seconds": {"start": "5", "end": "25.5"},
        "milliseconds": {"start": "00:00:10.250", "end": "00:00:20.75"},
        "percentages": {"video": "odd length", "start": "25%", "end": "62.5%"},
        "whole video with an odd length": {"video": "odd length", "start": None, "end": None},
        "file name with both times": {"file": "000010-000145.mp4", "filename_times": True},
        "file name with a start time": {"file": "000120.mp4", "filename_times": True},
        "file name with other digits after the start": {"file": "000120-abc.mp4", "filename_times": True},
        "file name without times": {"file": "SomethingElse.mp4", "filename_times": True},
    },
    "video": {
        "crop": {"video": "ultrawide", "crop": "440x0x2560x1440"},
        "width and height": {"resolution": "1280x720"},
        "different aspect ratio": {"resolution": "1000x1000"},
        "height": {"resolution": "720"},
        "percentage": {"resolution": "50%"},
        "percentage rounds to an even height": {"resolution": "33.3%"},
        "crop then height": {"video": "ultrawide", "crop": "440x0x2560x1440", "resolution": "1080"},
        "crop then percentage": {"video": "ultrawide", "crop": "440x0x2560x1440", "resolution": "75%"},
        "odd crop with an even resolution": {"crop": "0x0x1281x721", "resolution": "1280x720"},
        "odd size with a codec that allows it": {"codec": "vp9", "resolution": "1281x721"},
        "sideways video percentage": {"video": "phone video, sideways", "resolution": "50%"},
        "sideways video crop": {"video": "phone video, sideways", "crop": "0x0x1080x1920"},
        "sideways video percentage, old ffmpeg": {
            "video": "phone video, sideways, old ffmpeg",
            "ffmpeg": "4.4.2",
            "resolution": "50%",
        },
        "upside down video percentage": {"video": "phone video, upside down", "resolution": "50%"},
        "lower frame rate": {"framerate": 30},
        "same frame rate": {"framerate": 60},
        "higher frame rate is ignored": {"framerate": 120},
        "fractional source frame rate": {"video": "phone video, sideways", "framerate": 29},
    },
    "audio": {
        "first track by default": {"video": "game clip, 2 audio tracks"},
        "pick a track": {"video": "game clip, 2 audio tracks", "astreams": [1]},
        "mix every track": {"video": "game clip, 2 audio tracks", "amix": True},
        "mix and normalize": {"video": "game clip, 2 audio tracks", "amix": True, "amix_normalize": True},
        "mix some tracks": {"video": "OBS recording, 3 audio tracks", "amix": True, "astreams": [2, 0]},
        "mix one track": {"amix": True},
        "pick tracks without mixing": {"video": "OBS recording, 3 audio tracks", "astreams": [2, 0]},
        "mix with no audio": {"video": "game clip, 2 audio tracks", "amix": True, "no_audio": True},
        "wrong track with no audio": {"astreams": [7], "no_audio": True},
        "no audio in the video": {"video": "game clip, no audio"},
        "no audio in the video, bitrate from the video": {"video": "game clip, no audio", "audio_br": None},
        "no bitrate in an mkv": {"video": "OBS recording, 3 audio tracks", "file": "obs.mkv", "audio_br": None},
        "vp9 audio": {"video": "game clip, 2 audio tracks", "amix": True, "codec": "vp9"},
    },
    "hdr": {
        "zscale": {"video": "game clip, HDR10", "ffmpeg": "7.1.1", "configuration": ZSCALE},
        "scale": {"video": "game clip, HDR10"},
        "zscale wins when both work": {"video": "game clip, HDR10", "configuration": ZSCALE},
        "HLG": {"video": "game clip, HLG"},
        "nightly build": {"video": "game clip, HDR10", "ffmpeg": "N-119043-g1234567"},
        "ffmpeg can't convert it": {"video": "game clip, HDR10", "ffmpeg": "7.1.1"},
        "after crop and resolution": {
            "video": "game clip, HDR10",
            "configuration": ZSCALE,
            "crop": "0x0x1920x1080",
            "resolution": "720",
        },
        "with mixed audio": {"video": "game clip, HDR10", "amix": True},
        "nvenc": {"video": "game clip, HDR10", "codec": "hevc_nvenc", "configuration": ZSCALE},
        "vaapi": {"video": "game clip, HDR10", "codec": "h264_vaapi", "configuration": ZSCALE},
    },
    "ffmpeg versions": {
        "4 uses vsync": {"ffmpeg": "4.4.2-0ubuntu0.22.04.1"},
        "4 keeps the default nvenc preset": {"ffmpeg": "4.4.2-0ubuntu0.22.04.1", "codec": "h264_nvenc"},
        "5 uses fps_mode": {"ffmpeg": "n5.1"},
        "5 nvenc preset": {"ffmpeg": "n5.1", "codec": "h264_nvenc"},
        "nightly": {"ffmpeg": "N-119043-g1234567", "codec": "h264_nvenc"},
        "missing version": {"ffmpeg": ""},
    },
    "output": {
        "extension is corrected": {"output": "small.mkv"},
        "vp9 needs webm": {"output": "small.mp4", "codec": "vp9"},
        "no extension": {"output": "small"},
        "extra dots": {"output": "my.small.clip.mp4"},
    },
    "rejected": {
        "target larger than the video": {"target_filesize": 1000},
        "no bitrate left for video": {"target_filesize": 0.2},
        "end before start": {"start": "20", "end": "10"},
        "empty clip": {"start": "10", "end": "10"},
        "words for a time": {"start": "soon"},
        "too many parts in a time": {"start": "00:00:00:10"},
        "negative time": {"start": "-5"},
        "infinite time": {"end": "inf"},
        "percentage over 100": {"end": "101%"},
        "words for a percentage": {"end": "half%"},
        "impossible end time in the file name": {"file": "000120-000010.mp4", "filename_times": True},
        "crop too wide": {"crop": "0x0x1921x1080"},
        "crop offset too far down": {"crop": "0x2x1920x1080"},
        "crop wider than a sideways video": {"video": "phone video, sideways", "crop": "0x0x1920x1080"},
        "crop with three numbers": {"crop": "0x0x1920"},
        "odd crop": {"crop": "0x0x1281x720"},
        "odd resolution": {"resolution": "1281x720"},
        "odd height": {"codec": "x265", "resolution": "721"},
        "zero height": {"resolution": "0"},
        "zero percent": {"resolution": "0%"},
        "words for a resolution": {"resolution": "720p"},
        "audio track doesn't exist": {"astreams": [1]},
        "audio track in a silent video": {"video": "game clip, no audio", "astreams": [0]},
    },
}


def record(case: dict) -> dict:
    """Builds one case's commands and returns the case with them added, or with the error for a rejected case."""
    settings = {"target_filesize": 10, "audio_br": 96, "start": "00:00:10", "end": "00:00:30", "output": "small.mp4"}
    settings.update(case)
    about = {
        "video": settings.pop("video", "game clip"),
        "file": settings.pop("file", "clip.mp4"),
        "ffmpeg": settings.pop("ffmpeg", "9.0.1"),
        "configuration": settings.pop("configuration", NO_ZSCALE),
    }

    probe = deepcopy(VIDEOS[about["video"]])
    probe["program_version"] = {"version": about["ffmpeg"], "configuration": about["configuration"]}
    twopass.ffmpeg.probe = lambda *args, **kwargs: probe

    recorded = {**about, "settings": settings}
    try:
        result = TwoPass(Path(about["file"])).run(
            EncodeSettings(**{**settings, "output": Path(settings["output"])}), dry_run=True
        )
    except ValueError as exc:
        return {**recorded, "error": str(exc).replace("\033[31m", "").replace("\033[0m", "")}

    # ff4d makes the output path absolute, which is different on every computer
    here = str(Path.cwd().resolve()) + "/"
    return {**recorded, "commands": [[arg.removeprefix(here) for arg in command] for command in result.commands]}


def to_json(cases: dict) -> str:
    """JSON with one line per setting and per command, so a change to a command is a one-line diff."""
    text = []
    for name, case in cases.items():
        lines = []
        for key, value in case.items():
            if key == "commands":
                rows = ",\n".join(f"      {json.dumps(command)}" for command in value)
                lines.append(f'    "commands": [\n{rows}\n    ]')
            else:
                lines.append(f"    {json.dumps(key)}: {json.dumps(value)}")
        text.append(f"  {json.dumps(name)}: {{\n" + ",\n".join(lines) + "\n  }")
    return "{\n" + ",\n".join(text) + "\n}\n"


def main() -> None:
    logging.disable()  # the warnings aren't part of the baseline
    # Keep each command as a list of arguments instead of one string quoted for a terminal
    twopass.command_for_display = lambda ffoutput: [str(arg) for arg in ffoutput.compile()]

    FOLDER.mkdir(exist_ok=True)
    (FOLDER / "videos.json").write_text(json.dumps(VIDEOS, indent=2) + "\n")
    for topic, cases in CASES.items():
        recorded = {name: record(case) for name, case in cases.items()}
        wrong = [name for name, case in recorded.items() if ("error" in case) != (topic == "rejected")]
        if wrong:
            raise SystemExit(f"Unexpected result in {topic!r}: {wrong}\n{[recorded[name] for name in wrong]}")
        (FOLDER / f"{topic.replace(' ', '-')}.json").write_text(to_json(recorded))
        print(f"{topic}: {len(recorded)} cases")


if __name__ == "__main__":
    main()
