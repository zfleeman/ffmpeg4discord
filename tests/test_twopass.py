import logging
import shlex
import shutil
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock

import ffmpeg
import pytest

from ffmpeg4discord.__main__ import twopass_loop
from ffmpeg4discord.twopass import (
    CODEC_ENCODERS,
    VAAPI_CODECS,
    EncodeSettings,
    TwoPass,
    available_codecs,
    command_for_display,
    fps_mode_flag,
    parse_time,
    run_pass,
    seconds_from_ts_string,
    seconds_to_timestamp,
    tonemap_filters,
)


@pytest.fixture
def make_twopass(probe):
    """Build a TwoPass from the fake probe."""

    def _make(filename="test.mp4"):
        return TwoPass(Path(filename))

    return _make


def make_settings(**kwargs) -> EncodeSettings:
    """Settings for a 10 MiB encode to output.mp4. Keyword arguments override the defaults."""
    return EncodeSettings(**{"target_filesize": 10, "output": Path("output.mp4"), **kwargs})


# lets tests call _generate_params() without going through run()
BITRATE = {"b:v": 1000000}


@pytest.fixture
def passes(monkeypatch):
    """Record each ffmpeg pass instead of running it. Every output file reports a size of 10 MiB."""
    calls = []

    def fake_run_pass(ffoutput, pass_name, hint="", **run_kwargs):
        args = [str(arg) for arg in ffoutput.compile()]
        calls.append(SimpleNamespace(name=pass_name, args=args, run_kwargs=run_kwargs))
        return (b"", b"")

    monkeypatch.setattr("ffmpeg4discord.twopass.run_pass", fake_run_pass)
    monkeypatch.setattr("ffmpeg4discord.twopass.os.path.getsize", lambda _: 10 * 1024 * 1024)
    return calls


# --- timestamp helpers ---

TIMESTAMPS = [("01:02:03", 3723), ("00:00:00", 0), ("10:00:00", 36000), ("00:01:30.250", 90.25)]


@pytest.mark.parametrize("timestamp, seconds", TIMESTAMPS)
def test_seconds_from_ts_string(timestamp, seconds):
    assert seconds_from_ts_string(timestamp) == seconds


@pytest.mark.parametrize(
    "timestamp, seconds",
    [("1:30", 90), ("01:30.5", 90.5), ("90", 90), ("90.25", 90.25), ("5.750", 5.75), ("1:02:03.004", 3723.004)],
)
def test_seconds_from_ts_string_short_forms(timestamp, seconds):
    assert seconds_from_ts_string(timestamp) == pytest.approx(seconds)


@pytest.mark.parametrize("timestamp", ["", "abc", "1:2:3:4", "-5", "00:-1:00", "1::2", "inf", "nan"])
def test_seconds_from_ts_string_invalid(timestamp):
    with pytest.raises(ValueError, match="Invalid time"):
        seconds_from_ts_string(timestamp)


@pytest.mark.parametrize(
    "seconds, timestamp", [(5.75, "00:00:05.750"), (1.9999999, "00:00:02"), (0.001, "00:00:00.001")]
)
def test_seconds_to_timestamp_milliseconds(seconds, timestamp):
    assert seconds_to_timestamp(seconds) == timestamp


@pytest.mark.parametrize("timestamp, seconds", TIMESTAMPS)
def test_seconds_to_timestamp(timestamp, seconds):
    assert seconds_to_timestamp(seconds) == timestamp


@pytest.mark.parametrize(
    "value, duration, expected",
    [
        ("75%", 60, 45),
        ("0%", 60, 0),
        ("100%", 60, 60),
        ("33.3%", 100, 33.3),
        ("12.34567%", 100, 12.346),  # rounded to milliseconds
        ("00:00:10", 60, 10),
        ("90", 60, 90),
    ],
)
def test_parse_time(value, duration, expected):
    assert parse_time(value, duration) == expected


@pytest.mark.parametrize("value", ["abc%", "150%", "-5%", "abc"])
def test_parse_time_invalid(value):
    with pytest.raises(ValueError):
        parse_time(value, 60)


# --- reading the probe and trim times ---


def test_probe_values_are_read(make_twopass):
    tp = make_twopass()
    assert tp.duration == 120
    assert tp.ratio == pytest.approx(1920 / 1080)
    assert tp.init_framerate == 30
    assert tp.source_audio_br == 128000
    assert tp.input_filesize == pytest.approx(50.54, abs=0.01)


def test_fractional_duration_is_kept(probe, make_twopass):
    # rounding 5.9 s down to 5 would budget about 18% too much bitrate
    probe["format"]["duration"] = "5.9"
    assert make_twopass().clip_times(make_settings()) == (0, 5.9)


def test_audio_br_is_converted_to_bps(make_twopass):
    assert make_twopass()._audio_bitrate(make_settings(audio_br=96)) == 96000


def test_audio_br_defaults_to_the_source_bitrate(make_twopass):
    assert make_twopass()._audio_bitrate(make_settings()) == 128000


def test_source_bitrate_comes_from_the_first_audio_track(probe, make_twopass):
    # e.g. a ShadowPlay clip with game audio first and a lower-bitrate mic track second
    probe["streams"].append({"codec_type": "audio", "bit_rate": "64000", "index": 2})
    assert make_twopass().source_audio_br == 128000


def test_source_bitrate_falls_back_when_the_input_has_none(probe, make_twopass):
    # MKV files don't report a bitrate for each stream
    del probe["streams"][1]["bit_rate"]
    assert make_twopass().source_audio_br == 96000


def test_warns_when_no_audio_stream(probe, make_twopass, caplog):
    probe["streams"].pop()
    make_twopass()
    assert "no audio stream found" in caplog.text.lower()


@pytest.mark.parametrize(
    "times, ss, to",
    [
        ({"start": "00:00:10", "end": "00:01:00"}, "00:00:10", "00:01:00"),
        ({"end": "00:01:00"}, "00:00:00", "00:01:00"),
        ({"start": "00:00:10"}, "00:00:10", "00:02:00"),
        ({}, "00:00:00", "00:02:00"),
        ({"start": "50%", "end": "75%"}, "00:01:00", "00:01:30"),
        ({"start": "00:00:30", "end": "50%"}, "00:00:30", "00:01:00"),
        ({"start": "1:05.5", "end": "90.25"}, "00:01:05.500", "00:01:30.250"),
    ],
)
def test_trim_times(make_twopass, times, ss, to):
    start, end = make_twopass().clip_times(make_settings(**times))
    assert (seconds_to_timestamp(start), seconds_to_timestamp(end)) == (ss, to)


@pytest.mark.parametrize(
    "filename, start, end",
    [
        ("000010-000030.mp4", 10, 30),
        ("000010.mp4", 10, 120),
        ("badname.mp4", 0, 120),  # falls back to the whole video
    ],
)
def test_trim_times_from_filename(make_twopass, filename, start, end):
    assert make_twopass(filename).clip_times(make_settings(filename_times=True)) == (start, end)


def test_invalid_filename_times_warn(make_twopass, caplog):
    make_twopass("badname.mp4").clip_times(make_settings(filename_times=True))
    assert "invalid time format" in caplog.text.lower()


@pytest.mark.parametrize("start, end", [("00:02:00", "00:01:00"), ("00:01:00", "00:01:00")])
def test_end_not_after_start_raises(make_twopass, start, end):
    with pytest.raises(ValueError, match="Time Paradox"):
        make_twopass().clip_times(make_settings(start=start, end=end))


def test_end_not_after_start_message_has_no_indentation(make_twopass):
    with pytest.raises(ValueError) as excinfo:
        make_twopass().clip_times(make_settings(start="00:00:20", end="00:00:10"))
    message = str(excinfo.value)
    assert not any(line.startswith(" ") for line in message.splitlines())
    assert "Your video is 00:02:00 long" in message  # the test video is 120 seconds


def test_target_larger_than_input_raises(make_twopass):
    # the fake input is 53,000,000 bytes, about 50.5 MiB
    with pytest.raises(ValueError, match="larger than the input file"):
        make_twopass().run(make_settings(target_filesize=51), dry_run=True)


# --- bitrate budget ---


def test_bitrate_targets(make_twopass):
    # 10 MiB over 100 seconds is 819.2 kbps total. Minus 128 kbps audio leaves 691 kbps for video.
    assert make_twopass()._bitrate_targets(make_settings(), 100) == {
        "b:v": 691000,
        "minrate": 691000 * 0.5,
        "maxrate": 691000 * 1.45,
        "bufsize": 691000 * 2,
    }


def test_bitrate_targets_raise_when_audio_uses_whole_budget(make_twopass):
    # 20 MiB over 30 minutes is ~91 kbps total, less than the 96 kbps audio track.
    with pytest.raises(ValueError, match="no bitrate left for video"):
        make_twopass()._bitrate_targets(make_settings(target_filesize=20, audio_br=96), 1800)


def test_bitrate_targets_ignore_audio_when_no_audio(make_twopass):
    # Same budget as above, but without audio the whole ~91 kbps goes to video.
    targets = make_twopass()._bitrate_targets(make_settings(target_filesize=20, audio_br=96, no_audio=True), 1800)
    assert targets["b:v"] == 91000


def test_bitrate_targets_ignore_audio_without_an_audio_stream(probe, make_twopass):
    probe["streams"].pop()
    targets = make_twopass()._bitrate_targets(make_settings(target_filesize=20, audio_br=96), 1800)
    assert targets["b:v"] == 91000


# --- ffmpeg parameters ---


def test_generate_params_x264(make_twopass):
    params = make_twopass()._generate_params(make_settings(), BITRATE)
    assert params["pass1"]["c:v"] == "libx264"
    assert params["pass2"]["c:v"] == "libx264"
    assert params["pass2"]["c:a"] == "aac"
    assert params["pass2"]["b:v"] == 1000000


def test_generate_params_vp9(make_twopass):
    params = make_twopass()._generate_params(make_settings(codec="vp9"), BITRATE)
    assert params["pass2"]["c:a"] == "libopus"
    assert params["pass2"]["row-mt"] == 1
    assert params["pass2"]["cpu-used"] == 5
    assert params["pass2"]["deadline"] == "good"


def test_generate_params_x265_uses_x265_params(make_twopass):
    # x265 takes its pass number through -x265-params instead of -pass
    params = make_twopass()._generate_params(make_settings(codec="x265"), BITRATE)
    assert "pass" not in params["pass1"]
    assert "pass" not in params["pass2"]
    assert params["pass1"]["x265-params"] == "pass=1"
    assert params["pass2"]["x265-params"] == "pass=2"
    assert params["pass2"]["c:v"] == "libx265"


def test_generate_params_hardware_codec_has_no_pass_flags(make_twopass):
    params = make_twopass()._generate_params(make_settings(codec="h264_videotoolbox"), BITRATE)
    assert "pass" not in params["pass1"]
    assert "pass" not in params["pass2"]
    assert params["pass2"]["c:v"] == "h264_videotoolbox"
    assert params["pass2"]["c:a"] == "aac"


# VA-API gets its 8-bit 4:2:0 from the nv12 upload instead (test_vaapi_uploads_frames_to_the_gpu)
@pytest.mark.parametrize("codec", [c for c in CODEC_ENCODERS if c not in VAAPI_CODECS])
def test_generate_params_forces_yuv420p(make_twopass, codec):
    """10-bit and 4:4:4 sources must be converted to 8-bit 4:2:0 so the output plays everywhere."""
    params = make_twopass()._generate_params(make_settings(codec=codec), BITRATE)
    assert params["pass1"]["pix_fmt"] == "yuv420p"
    assert params["pass2"]["pix_fmt"] == "yuv420p"


def test_generate_params_lowers_framerate(make_twopass):
    params = make_twopass()._generate_params(make_settings(framerate=15), BITRATE)
    assert params["pass1"]["r"] == 15
    assert params["pass2"]["r"] == 15


def test_generate_params_keeps_source_framerate_when_asked_for_more(make_twopass, caplog):
    params = make_twopass()._generate_params(make_settings(framerate=60), BITRATE)
    assert "r" not in params["pass1"]
    assert "r" not in params["pass2"]
    assert "desired framerate" in caplog.text.lower()


# --- filters ---


def test_apply_video_filters_crop_and_resolution(make_twopass):
    video = MagicMock()
    video.crop.return_value = video
    video.filter.return_value = video
    make_twopass()._apply_video_filters(video, make_settings(crop="10x20x640x360", resolution="1280x720"))
    video.crop.assert_called_once_with(x="10", y="20", width="640", height="360")
    video.filter.assert_called_once_with("scale", 1280, 720)


def test_apply_video_filters_warns_on_aspect_ratio_mismatch(make_twopass, caplog):
    # the source is 16:9 and 1280x800 is 16:10
    video = MagicMock()
    video.filter.return_value = video
    make_twopass()._apply_video_filters(video, make_settings(resolution="1280x800"))
    assert "aspect ratio does not match" in caplog.text.lower()


@pytest.mark.parametrize(
    "settings, scale",
    [
        ({"resolution": "1280x720"}, "scale=1280:720"),
        ({"resolution": "720"}, "scale=-2:720"),
        ({"resolution": "50%"}, "scale=-2:540"),
        ({"resolution": "33%"}, "scale=-2:356"),  # 356.4 rounds to an even height
        ({"resolution": "50%", "crop": "0x0x1280x720"}, "scale=-2:360"),  # a percentage of the cropped height
        ({"resolution": 720}, "scale=-2:720"),  # a config file can give a number
    ],
)
def test_run_scales_to_the_resolution(make_twopass, passes, settings, scale):
    make_twopass().run(make_settings(**settings))
    assert scale in " ".join(passes[-1].args)


def test_height_only_resolution_does_not_warn_about_aspect_ratio(make_twopass, passes, caplog):
    make_twopass().run(make_settings(crop="0x0x1440x1080", resolution="720"))
    assert "aspect ratio does not match" not in caplog.text.lower()


def test_crop_does_not_change_the_next_encodes_aspect_ratio(make_twopass, caplog):
    # A 4:3 crop once overwrote the source's ratio, so a later 16:9 resize without a crop warned.
    tp = make_twopass()
    video = MagicMock()
    video.crop.return_value = video
    video.filter.return_value = video
    tp._apply_video_filters(video, make_settings(crop="0x0x1440x1080"))
    tp._apply_video_filters(video, make_settings(resolution="1280x720"))
    assert "aspect ratio does not match" not in caplog.text.lower()
    assert tp.ratio == pytest.approx(1920 / 1080)


@pytest.mark.parametrize("astreams, expected", [(None, "a:0"), ([1, 0], "a:1")])
def test_apply_audio_filters_without_mixing_keeps_one_track(probe, make_twopass, astreams, expected):
    # two audio tracks, like ShadowPlay with a separate mic track; only one fits the bitrate budget
    probe["streams"].append({"codec_type": "audio", "bit_rate": "128000", "index": 2})
    audio = make_twopass()._apply_audio_filters(ffmpeg.input("test.mp4"), make_settings(astreams=astreams))
    assert audio.selector == expected


def test_apply_audio_filters_mixes_selected_tracks(probe, make_twopass):
    # three audio tracks, mixing the first and last
    for index in (2, 3):
        probe["streams"].append({"codec_type": "audio", "bit_rate": "128000", "index": index})
    settings = make_settings(amix=True, astreams=[0, 2])
    audio = make_twopass()._apply_audio_filters(ffmpeg.input("test.mp4"), settings)
    assert audio.node.name == "amix"
    assert audio.node.kwargs == {"normalize": 0, "inputs": 2}
    assert [edge.upstream_selector for edge in audio.node.incoming_edges] == ["a:0", "a:2"]


def test_apply_audio_filters_mixes_all_tracks_when_none_selected(probe, make_twopass):
    probe["streams"].append({"codec_type": "audio", "bit_rate": "128000", "index": 2})
    settings = make_settings(amix=True, astreams=None, amix_normalize=True)
    audio = make_twopass()._apply_audio_filters(ffmpeg.input("test.mp4"), settings)
    assert audio.node.name == "amix"
    assert audio.node.kwargs == {"normalize": 1, "inputs": 2}
    assert [edge.upstream_selector for edge in audio.node.incoming_edges] == ["a:0", "a:1"]


def test_apply_audio_filters_empty_selection_returns_none(make_twopass):
    settings = make_settings(amix=True, astreams=[])
    assert make_twopass()._apply_audio_filters(ffmpeg.input("test.mp4"), settings) is None


# --- running the encode ---


def test_run_returns_output_size(make_twopass, passes):
    assert make_twopass().run(make_settings(verbose=True)).output_filesize == pytest.approx(10, abs=0.01)


def test_run_two_passes_with_audio(make_twopass, passes):
    result = make_twopass().run(make_settings())
    first, second = passes
    assert (first.name, second.name) == ("first", "second")
    assert "pipe:" in first.args
    assert first.run_kwargs == {"capture_stdout": True}
    assert result.output_filename in second.args
    assert "0:a:0" in second.args
    assert second.run_kwargs == {"overwrite_output": True}


def test_run_without_audio_stream_outputs_video_only(probe, make_twopass, passes):
    probe["streams"].pop()
    make_twopass().run(make_settings(audio_br=96))
    assert "0:a:0" not in passes[-1].args


def test_run_no_audio_flag_omits_audio(make_twopass, passes):
    make_twopass().run(make_settings(no_audio=True))
    assert "0:a:0" not in passes[-1].args


@pytest.mark.parametrize("astreams", [[3], [0, 3]])
def test_run_rejects_audio_tracks_past_the_end(probe, make_twopass, passes, astreams):
    for index in (2, 3):
        probe["streams"].append({"codec_type": "audio", "bit_rate": "128000", "index": index})
    message = "Audio track 3 doesn't exist. This file has 3 audio tracks, numbered 0 to 2."
    with pytest.raises(ValueError, match=message):
        make_twopass().run(make_settings(amix=True, astreams=astreams))
    assert passes == []


def test_run_rejects_audio_track_when_the_file_has_none(probe, make_twopass, passes):
    probe["streams"].pop()
    with pytest.raises(ValueError, match="Audio track 0 doesn't exist. This file has no audio tracks."):
        make_twopass().run(make_settings(astreams=[0]))


def test_run_ignores_audio_track_numbers_with_no_audio(make_twopass, passes):
    make_twopass().run(make_settings(no_audio=True, astreams=[7]))
    assert "0:a:0" not in passes[-1].args


def test_run_hardware_codec_skips_first_pass(make_twopass, passes):
    make_twopass().run(make_settings(codec="hevc_videotoolbox"))
    assert [p.name for p in passes] == ["single"]
    assert "pipe:" not in passes[0].args


@pytest.mark.parametrize(
    "output, codec, suffix",
    [
        ("output.txt", "x264", ".mp4"),
        ("output.webm", "x264", ".mp4"),
        ("output.mp4", "vp9-speed", ".webm"),
    ],
)
def test_run_fixes_output_suffix_for_codec(make_twopass, passes, caplog, output, codec, suffix):
    result = make_twopass().run(make_settings(output=Path(output), codec=codec))
    assert result.output_filename.endswith(suffix)
    assert "output file name ends with" in caplog.text.lower()


def test_run_output_directory_gets_generated_filename(make_twopass, passes, tmp_path):
    result = make_twopass().run(make_settings(output=tmp_path))
    output = Path(result.output_filename)
    assert output.parent == tmp_path.resolve()
    assert output.name.startswith("small_")


def test_run_refuses_to_write_over_the_input(make_twopass, passes, tmp_path):
    clip, same_file = tmp_path / "clip.mp4", tmp_path / "other-name.mp4"
    clip.write_bytes(b"video bytes")
    same_file.hardlink_to(clip)  # two names for one file, like CLIP.mp4 and clip.mp4 on Windows and macOS
    with pytest.raises(ValueError, match="is the input video itself"):
        make_twopass(clip).run(make_settings(output=same_file))
    assert passes == []


def test_loop_gives_up_when_nothing_fits(make_twopass, passes, monkeypatch):
    # Every output is 10 MiB, so each retry asks for less until there's no bitrate left
    monkeypatch.setattr(Path, "unlink", lambda *args, **kwargs: None)
    with pytest.raises(ValueError, match="Couldn't get the output under 9 MiB"):
        twopass_loop(make_twopass(), make_settings(target_filesize=9, no_audio=True))
    assert len(passes) > 2


# --- two-pass stats files (issue #89) ---


def without_pass_log(args: list[str]) -> list[str]:
    """`args` without "-passlogfile <path>"."""
    i = args.index("-passlogfile")
    return args[:i] + args[i + 2 :]


def test_run_keeps_pass_stats_in_a_temp_folder(make_twopass, passes, tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    make_twopass().run(make_settings())
    first_log = passes[0].args[passes[0].args.index("-passlogfile") + 1]
    second_log = passes[1].args[passes[1].args.index("-passlogfile") + 1]
    # the second pass reads the stats the first pass wrote
    assert first_log == second_log
    assert Path(first_log).name == "ffmpeg2pass"
    assert Path(first_log).parent.name.startswith("ff4d-")
    assert Path(first_log).parent != tmp_path
    # the folder is deleted once the encode is done
    assert not Path(first_log).parent.exists()


def test_each_run_gets_its_own_stats_folder(make_twopass, passes):
    tp = make_twopass()
    tp.run(make_settings())
    tp.run(make_settings())
    folders = {Path(p.args[p.args.index("-passlogfile") + 1]).parent for p in passes}
    assert len(folders) == 2


def test_stats_folder_is_deleted_when_ffmpeg_fails(make_twopass, monkeypatch):
    folders = []

    def failing_pass(ffoutput, pass_name, hint="", **run_kwargs):
        args = [str(arg) for arg in ffoutput.compile()]
        folders.append(Path(args[args.index("-passlogfile") + 1]).parent)
        raise RuntimeError("ffmpeg failed")

    monkeypatch.setattr("ffmpeg4discord.twopass.run_pass", failing_pass)
    with pytest.raises(RuntimeError):
        make_twopass().run(make_settings())
    assert not folders[0].exists()


def test_run_uses_the_callers_stats_folder_and_leaves_it(make_twopass, passes, tmp_path):
    make_twopass().run(make_settings(), log_dir=str(tmp_path))
    assert [p.args[p.args.index("-passlogfile") + 1] for p in passes] == [str(tmp_path / "ffmpeg2pass")] * 2
    assert tmp_path.exists()  # the caller deletes it


@pytest.mark.parametrize("codec, flag", [("x264", "-passlogfile"), ("vp9", "-passlogfile"), ("x265", "-x265-params")])
def test_reusing_the_first_pass_runs_only_the_second(make_twopass, passes, tmp_path, codec, flag):
    tp = make_twopass()
    tp.run(make_settings(codec=codec), log_dir=str(tmp_path))
    tp.run(make_settings(codec=codec, target_filesize=8), log_dir=str(tmp_path), reuse_first_pass=True)
    assert [p.name for p in passes] == ["first", "second", "second"]
    # the retry reads the stats the first attempt's first pass wrote
    stats = [p.args[p.args.index(flag) + 1].split("stats=")[-1] for p in passes]
    assert stats[0] == stats[2]


def test_reusing_the_first_pass_does_not_change_hardware_codecs(make_twopass, passes, tmp_path):
    make_twopass().run(make_settings(codec="h264_nvenc"), log_dir=str(tmp_path), reuse_first_pass=True)
    assert [p.name for p in passes] == ["single"]


def test_a_retry_starts_with_an_empty_progress_file(make_twopass, passes, tmp_path):
    stale = tmp_path / "second-progress.txt"
    stale.write_text("out_time_us=10000000\n")  # left by the last attempt's second pass
    seen = []
    make_twopass().run(
        make_settings(), log_dir=str(tmp_path), reuse_first_pass=True, on_pass=lambda name, f: seen.append(f.exists())
    )
    assert seen == [False]


def test_x265_keeps_its_stats_in_x265_params(make_twopass, passes):
    make_twopass().run(make_settings(codec="x265"))
    first = passes[0].args[passes[0].args.index("-x265-params") + 1]
    second = passes[1].args[passes[1].args.index("-x265-params") + 1]
    assert first.startswith("pass=1:stats=") and second.startswith("pass=2:stats=")
    assert first.split(":stats=")[1] == second.split(":stats=")[1]
    assert first.endswith("x265_2pass.log")
    assert "-passlogfile" not in passes[0].args  # x265 ignores it


def test_x265_stats_path_escapes_ffmpeg_separators():
    # A Windows drive letter's colon would otherwise split x265-params, and a quote in a user name would start a string.
    params = TwoPass._with_pass_log({"x265-params": "pass=1"}, "x265", "C:/Users/O'Brien/Temp/ff4d-abc")
    assert params["x265-params"] == r"pass=1:stats=C\:/Users/O\'Brien/Temp/ff4d-abc/x265_2pass.log"


@pytest.mark.parametrize("codec", CODEC_ENCODERS)
def test_run_puts_mp4_index_at_the_front(make_twopass, passes, codec):
    make_twopass().run(make_settings(codec=codec))
    *first, last = passes
    has_faststart = "-movflags" in last.args and last.args[last.args.index("-movflags") + 1] == "+faststart"
    assert has_faststart == (codec != "vp9")  # vp9 writes .webm, which has no movflags
    assert all("-movflags" not in p.args for p in first)


@pytest.mark.parametrize("codec", CODEC_ENCODERS)
def test_every_pass_uses_constant_frame_rate(make_twopass, passes, codec):
    # Pass 2 reads pass 1's stats frame by frame. Different frame timing gave AV1 a frame count it crashed on.
    make_twopass().run(make_settings(codec=codec))
    for p in passes:
        assert p.args[p.args.index("-fps_mode") + 1] == "cfr"


def test_old_ffmpeg_gets_vsync_on_every_pass(probe, make_twopass, passes):
    probe["program_version"] = {"version": "4.4.2"}
    make_twopass().run(make_settings())
    assert [p.args[p.args.index("-vsync") + 1] for p in passes] == ["cfr", "cfr"]


def test_hardware_codecs_have_no_stats_file(make_twopass, passes):
    make_twopass().run(make_settings(codec="h264_nvenc"))
    assert "-passlogfile" not in passes[0].args


@pytest.mark.parametrize("codec", ["h264_nvenc", "hevc_nvenc", "av1_nvenc"])
def test_nvenc_uses_its_best_preset(make_twopass, passes, codec):
    make_twopass().run(make_settings(codec=codec))
    args = passes[0].args
    assert args[args.index("-preset") + 1] == "p7"


def test_old_ffmpeg_keeps_the_default_nvenc_preset(probe, make_twopass, passes):
    probe["program_version"] = {"version": "4.4.2"}
    make_twopass().run(make_settings(codec="h264_nvenc"))
    assert "-preset" not in passes[0].args


def test_av1_nvenc_runs_one_pass_with_av1_overrides(make_twopass, passes):
    make_twopass().run(make_settings(codec="av1_nvenc"))
    assert len(passes) == 1
    args = passes[0].args
    assert args[args.index("-c:v") + 1] == "av1_nvenc"
    assert args[args.index("-tag:v") + 1] == "av01"
    assert args[args.index("-c:a") + 1] == "libopus"
    # libaom's speed options would be ignored by NVENC, so they aren't passed
    assert "-pass" not in args and "-cpu-used" not in args


@pytest.mark.parametrize(
    "codec, tag, audio, preset",
    [
        ("h264_amf", None, "aac", "quality"),
        ("hevc_amf", "hvc1", "aac", "quality"),
        ("av1_amf", "av01", "libopus", "high_quality"),
    ],
)
def test_amf_runs_one_pass_with_its_best_preset(make_twopass, passes, codec, tag, audio, preset):
    make_twopass().run(make_settings(codec=codec))
    assert len(passes) == 1
    args = passes[0].args
    assert args[args.index("-c:v") + 1] == codec
    assert args[args.index("-quality") + 1] == preset
    assert args[args.index("-c:a") + 1] == audio
    assert (args[args.index("-tag:v") + 1] if "-tag:v" in args else None) == tag


@pytest.mark.parametrize(
    "codec, tag, audio",
    [("h264_vaapi", None, "aac"), ("av1_vaapi", "av01", "libopus")],
)
def test_vaapi_uploads_frames_to_the_gpu(make_twopass, passes, codec, tag, audio):
    make_twopass().run(make_settings(codec=codec, resolution="1280x720"))
    assert len(passes) == 1
    args = passes[0].args
    assert args[args.index("-c:v") + 1] == codec
    assert args[args.index("-rc_mode") + 1] == "VBR"
    assert args[args.index("-c:a") + 1] == audio
    assert (args[args.index("-tag:v") + 1] if "-tag:v" in args else None) == tag
    # the upload has to come last, after the CPU filters, and replaces -pix_fmt, which the GPU frames can't take
    graph = args[args.index("-filter_complex") + 1]
    assert graph.index("scale=") < graph.index("format=nv12") < graph.index("hwupload")
    assert "-pix_fmt" not in args
    assert args[args.index("-init_hw_device") + 1] == "vaapi=va"
    assert args[args.index("-filter_hw_device") + 1] == "va"


def test_shown_commands_leave_out_the_temp_stats_folder(make_twopass, passes):
    for codec in ["x264", "x265"]:
        commands = make_twopass().run(make_settings(codec=codec)).commands
        assert all("ff4d-" not in command and "passlogfile" not in command for command in commands)


# --- progress for the web UI (issue #104) ---


def test_run_tells_on_pass_about_each_pass_before_it_starts(make_twopass, passes):
    calls = []
    make_twopass().run(make_settings(), on_pass=lambda name, path: calls.append((name, path, len(passes))))
    assert [(name, started) for name, _, started in calls] == [("first", 0), ("second", 1)]
    for (_, path, _), ran in zip(calls, passes, strict=True):
        # each pass writes its progress to the file on_pass was given, inside the encode's temp folder
        assert ran.args[ran.args.index("-progress") + 1] == str(path)
        assert path.parent.name.startswith("ff4d-")


def test_run_hardware_codec_reports_a_single_pass(make_twopass, passes):
    calls = []
    make_twopass().run(make_settings(codec="h264_nvenc"), on_pass=lambda name, path: calls.append(name))
    assert calls == ["single"]


def test_run_without_on_pass_writes_no_progress(make_twopass, passes):
    make_twopass().run(make_settings())
    assert all("-progress" not in p.args for p in passes)


# --- showing the ffmpeg commands (issue #92) ---


def test_run_saves_the_commands_it_ran(make_twopass, passes, monkeypatch):
    monkeypatch.setattr("ffmpeg4discord.twopass.sys.platform", "linux")
    result = make_twopass().run(make_settings())
    first, second = (shlex.split(command) for command in result.commands)
    # the same arguments ff4d ran, minus the temp stats file, "-loglevel error -stats" at the end,
    # and with pass 1's pipe: swapped out
    assert first == [*without_pass_log(passes[0].args)[:-4], "/dev/null"]
    assert second == without_pass_log(passes[1].args)[:-3]


def test_run_hardware_codec_saves_one_command(make_twopass, passes):
    assert len(make_twopass().run(make_settings(codec="h264_nvenc")).commands) == 1


def test_dry_run_saves_commands_without_running_ffmpeg(make_twopass, passes):
    result = make_twopass().run(make_settings(), dry_run=True)
    assert result.output_filesize == 0
    assert passes == []
    assert len(result.commands) == 2


@pytest.mark.parametrize(
    "settings, message",
    [
        ({"resolution": "1280x721"}, "x264 needs an even width and height, but the Resolution"),
        ({"resolution": "721"}, "x264 needs an even width and height, but the Resolution"),
        ({"codec": "x265", "resolution": "721"}, "x265 needs an even width and height, but the Resolution"),
        ({"resolution": "720p"}, "Invalid Resolution"),
        ({"codec": "vp9", "resolution": "0"}, "Invalid Resolution"),
        ({"resolution": "0%"}, "Invalid Resolution"),
        ({"codec": "x265", "crop": "0x0x641x360"}, "x265 needs an even width and height, but the Crop"),
        ({"crop": "0x0x1921x1080"}, "goes past the edge of the 1920x1080 video"),
        ({"crop": "0x100x1920x1080", "codec": "vp9"}, "goes past the edge"),
    ],
)
def test_run_rejects_sizes_ffmpeg_cannot_use(make_twopass, passes, settings, message):
    with pytest.raises(ValueError, match=message):
        make_twopass().run(make_settings(**settings), dry_run=True)


@pytest.mark.parametrize(
    "settings",
    [
        {"codec": "vp9", "resolution": "1281x721"},  # only x264 and x265 need even sizes
        {"codec": "vp9", "resolution": "721"},
        {"crop": "0x0x641x360", "resolution": "640x360"},  # the resolution sets the output size
        {"crop": "1280x0x640x1080"},  # touches the right edge, but stays inside
    ],
)
def test_run_accepts_sizes_ffmpeg_can_use(make_twopass, passes, settings):
    make_twopass().run(make_settings(**settings), dry_run=True)


def test_crop_is_checked_against_the_rotated_size(probe, make_twopass, passes):
    # A phone video stored as 1920x1080 with a 90 degree rotation is 1080x1920 to ffmpeg's filters
    probe["streams"][0]["side_data_list"] = [{"side_data_type": "Display Matrix", "rotation": -90}]
    tp = make_twopass()
    assert (tp.width, tp.height) == (1080, 1920)
    tp.run(make_settings(crop="0x0x1080x1920"), dry_run=True)
    with pytest.raises(ValueError, match="past the edge of the 1080x1920 video"):
        tp.run(make_settings(crop="0x0x1920x1080"), dry_run=True)


def test_one_twopass_runs_encodes_with_different_settings(make_twopass, passes):
    # The web UI reuses one TwoPass for every encode, so a setting must not leak into the next one.
    tp = make_twopass()
    cropped = tp.run(make_settings(crop="0x0x640x360", codec="vp9"), dry_run=True)
    plain = tp.run(make_settings(), dry_run=True)
    assert "crop" in cropped.commands[0] and "libvpx-vp9" in cropped.commands[0]
    assert "crop" not in plain.commands[0] and "libx264" in plain.commands[0]


@pytest.mark.parametrize(
    "platform, expected",
    [
        (
            "darwin",
            "ffmpeg -i 'C:\\Videos\\my clip.mp4' -filter_complex '[0]scale=1280:-2[s0]' -map '[s0]' "
            "-f null -metadata 'title=\"x\"' /dev/null",
        ),
        (
            "win32",
            'ffmpeg -i "C:\\Videos\\my clip.mp4" -filter_complex "[0]scale=1280:-2[s0]" -map "[s0]" '
            '-f null -metadata "title=\\"x\\"" NUL',
        ),
    ],
)
def test_command_for_display_quotes_for_the_platform(monkeypatch, platform, expected):
    monkeypatch.setattr("ffmpeg4discord.twopass.sys.platform", platform)
    ffoutput = (
        ffmpeg.input("C:\\Videos\\my clip.mp4")
        .filter("scale", 1280, -2)
        .output("pipe:", f="null", metadata='title="x"')
    )
    assert command_for_display(ffoutput) == expected


# --- ffmpeg version detection (issue #66) ---


@pytest.mark.parametrize(
    "version, flag",
    [
        ("9.0.1", "fps_mode"),
        ("5.0.1", "fps_mode"),
        ("n7.1", "fps_mode"),  # Arch and some other distros prefix an "n"
        ("4.4.2-0ubuntu0.22.04.1", "vsync"),
        ("n4.4", "vsync"),
        ("N-119043-g1234567", "fps_mode"),  # nightly builds have no number and are always newer than 5.0
    ],
)
def test_fps_mode_flag(version, flag):
    assert fps_mode_flag({"program_version": {"version": version}}) == flag


def test_fps_mode_flag_without_version_section():
    assert fps_mode_flag({}) == "fps_mode"


def test_generate_params_uses_the_detected_flag(probe, make_twopass):
    """The detected flag has to reach the actual first-pass parameters, which is what broke in #66."""
    probe["program_version"]["version"] = "4.4.2"
    params = make_twopass()._generate_params(make_settings(), BITRATE)
    assert params["pass1"]["vsync"] == "cfr"
    assert "fps_mode" not in params["pass1"]


def test_probe_requests_the_version_section(probe, monkeypatch):
    """Without this kwarg the probe output has no version to read."""
    mock_probe = MagicMock(return_value=probe)
    monkeypatch.setattr("ffmpeg4discord.twopass.ffmpeg.probe", mock_probe)
    TwoPass(Path("test.mp4"))
    assert "show_program_version" in mock_probe.call_args.kwargs


# --- codec list ---


@pytest.mark.parametrize(
    "platform, offered",
    [
        ("darwin", {"h264_videotoolbox", "hevc_videotoolbox"}),
        ("win32", {"h264_amf", "hevc_amf", "av1_amf"}),
        ("linux", {"h264_vaapi", "av1_vaapi"}),
    ],
)
def test_available_codecs_offers_each_platform_only_its_own_hardware_codecs(monkeypatch, platform, offered):
    monkeypatch.setattr("ffmpeg4discord.twopass.sys.platform", platform)
    codecs = available_codecs()
    os_specific = {c for c in codecs if any(api in c for api in ("videotoolbox", "amf", "vaapi"))}
    assert os_specific == offered
    assert {"x264", "h264_nvenc", "av1_nvenc"} <= set(codecs)


# --- run_pass error handling ---


def test_run_pass_returns_ffmpeg_output_and_forwards_kwargs():
    ffoutput = MagicMock()
    ffoutput.run.return_value = (b"out", b"err")
    assert run_pass(ffoutput, "first", capture_stdout=True) == (b"out", b"err")
    ffoutput.run.assert_called_once_with(capture_stdout=True)


def test_run_pass_turns_ffmpeg_error_into_readable_error():
    ffoutput = MagicMock()
    ffoutput.run.side_effect = ffmpeg.Error("ffmpeg", b"", b"")
    # compile() mixes strings and Path objects, which is why run_pass stringifies each argument.
    ffoutput.compile.return_value = ["ffmpeg", "-i", Path("in.mp4"), "out.mp4"]

    with pytest.raises(RuntimeError) as excinfo:
        run_pass(ffoutput, "second", overwrite_output=True)

    assert "second pass" in str(excinfo.value)
    assert "ffmpeg -i in.mp4 out.mp4" in str(excinfo.value)
    assert isinstance(excinfo.value.__cause__, ffmpeg.Error)


def test_run_pass_adds_hint_to_error():
    ffoutput = MagicMock()
    ffoutput.run.side_effect = ffmpeg.Error("ffmpeg", b"", b"")
    ffoutput.compile.return_value = ["ffmpeg"]
    with pytest.raises(RuntimeError) as excinfo:
        run_pass(ffoutput, "single", hint="try x264")
    # the hint gets its own paragraph, inside the red text
    assert str(excinfo.value).endswith("\n\ntry x264\033[0m")


# --- HDR tone mapping (issue #77) ---


def test_tonemap_prefers_zscale_when_built_with_libzimg(probe):
    probe["program_version"].update(version="7.1", configuration="--enable-gpl --enable-libzimg")
    chain = tonemap_filters(probe)
    assert [name for name, _ in chain] == ["zscale", "format", "zscale", "tonemap", "zscale"]


@pytest.mark.parametrize("version", ["8.1.2", "N-119043-g1234567"])
def test_tonemap_falls_back_to_scale_on_ffmpeg_8(probe, version):
    probe["program_version"]["version"] = version
    chain = tonemap_filters(probe)
    assert [name for name, _ in chain] == ["scale", "format", "tonemap", "scale"]


def test_tonemap_unavailable_on_old_ffmpeg_without_zscale(probe):
    probe["program_version"]["version"] = "7.1"
    assert tonemap_filters(probe) is None


@pytest.mark.parametrize("transfer", ["smpte2084", "arib-std-b67"])
def test_hdr_source_is_tone_mapped_and_tagged_bt709(probe, make_twopass, transfer):
    probe["program_version"]["version"] = "8.1.2"
    probe["streams"][0]["color_transfer"] = transfer
    tp = make_twopass()
    assert tp.tonemap is not None

    params = tp._generate_params(make_settings(), BITRATE)
    assert params["pass2"]["color_trc"] == "bt709"
    assert params["pass2"]["colorspace"] == "bt709"

    video = MagicMock()
    video.filter.return_value = video
    tp._apply_video_filters(video, make_settings())
    assert "tonemap" in [c.args[0] for c in video.filter.call_args_list]


def test_sdr_source_is_left_alone(probe, make_twopass):
    probe["program_version"]["version"] = "8.1.2"
    probe["streams"][0]["color_transfer"] = "bt709"
    tp = make_twopass()
    assert tp.tonemap is None
    assert "color_trc" not in tp._generate_params(make_settings(), BITRATE)["pass2"]


def test_hdr_on_old_ffmpeg_warns_and_skips(probe, make_twopass, caplog):
    probe["program_version"]["version"] = "7.1"
    probe["streams"][0]["color_transfer"] = "smpte2084"
    with caplog.at_level(logging.WARNING):
        tp = make_twopass()
    assert tp.tonemap is None
    assert "HDR" in caplog.text


# --- a real encode ---


@pytest.mark.slow
@pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg is not installed")
def test_real_encode_lands_under_target(tmp_path, monkeypatch):
    # ffmpeg writes its two-pass log files to the working directory
    monkeypatch.chdir(tmp_path)

    # a 2-second test pattern with a tone. Noise keeps it from compressing below the target.
    clip = tmp_path / "clip.mp4"
    video = ffmpeg.input("testsrc=duration=2:size=640x360:rate=30", f="lavfi").filter("noise", alls=60, allf="t")
    audio = ffmpeg.input("sine=duration=2", f="lavfi")
    ffmpeg.output(video, audio, str(clip), **{"b:v": "4M"}).run(quiet=True)

    result = twopass_loop(TwoPass(clip), EncodeSettings(target_filesize=0.5, output=tmp_path / "small.mp4"))

    assert Path(result.output_filename).exists()
    assert result.output_filesize < 0.5
