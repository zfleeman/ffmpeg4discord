# ffmpeg4discord (`ff4d`) -- Target File Size Video Compression for Discord with FFmpeg

`ff4d` is a standalone command-line tool and local Web UI that compresses video files to fit under a target file size, making them easy to share on Discord and other messaging platforms with file size limits. It is especially useful for quickly preparing large game clips (such as NVIDIA ShadowPlay or OBS recordings) for upload without opening a video editor.

## Installation

`ff4d` ships as a single self-contained binary with no Python runtime required.

### Download a prebuilt binary or package

Download the latest release for Windows, macOS, or Linux from the [GitHub Releases](https://github.com/zfleeman/ffmpeg4discord/releases/latest) page:

- **macOS:** extract the `.tar.gz` and place `ff4d` on your `PATH` (Homebrew formula support is planned, which will also install `ffmpeg` automatically).
- **Windows:** extract the `.zip` and place `ff4d.exe` on your `PATH` (winget support is planned, which will also install `ffmpeg` automatically).
- **Linux:** install the `.deb` (`sudo apt install ./ff4d_*.deb`) or `.rpm` (`sudo dnf install ./ff4d_*.rpm`) package from GitHub Releases—both declare `ffmpeg` as a dependency—or extract the `.tar.gz` binary into `~/.local/bin`.

### Build from source (requires Go 1.27+)

```bash
go install github.com/zfleeman/ffmpeg4discord/cmd/ff4d@latest
```

### FFmpeg dependency

`ff4d` requires `ffmpeg` and `ffprobe` on your `PATH`.

- **macOS (Homebrew):** `brew install ffmpeg`
- **Windows (winget):** `winget install Gyan.FFmpeg`
- **Linux:** installed automatically with the `.deb`/`.rpm` packages, or via your distro's package manager (e.g. `sudo apt install ffmpeg`, `sudo dnf install ffmpeg`)

> **NOTE:** This tool relies on the external `ffmpeg` binary, and updates to FFmpeg can occasionally change flag behavior; please open an issue if you run into trouble.

## Usage

Run `ff4d` in your terminal with flags **before** the input filename:

```bash
ff4d [flags] <path-to-file.mp4>
```

Compress a whole video down to 10 MiB:

```bash
ff4d -s 10 cool_clip.mp4
```

Trim a 20-second section from `cool_clip.mp4` starting at 10 seconds and ending at 30 seconds, targeting under 10 MiB:

```bash
ff4d --from 00:00:10 --to 00:00:30 -s 10 cool_clip.mp4
```

### Optional Flags

> **Boolean flags** follow Go's standard `flag` convention: pass `--flag` to enable and `--flag=false` to disable (for example, `--approx=false` or `--web=false` to override a JSON config file).

| Flag | Default | Example | Description |
|---|---|---|---|
| `-o`, `--output` | current working directory | `-o "C:/Users/zflee/A Folder"`<br>`-o "C:/Users/zflee/Desktop/filename.mp4"` | Output directory **or** full output filename. A directory gets a generated timestamped filename; a filename's extension is corrected automatically if it doesn't match the selected codec. |
| `-s`, `--target-filesize` | `20` | `-s 10` | Target output file size in MiB. `ff4d` retries at a lower bitrate until the output lands under this size (unless `--approx` is set). |
| `-a`, `--audio-br` | `96` | `-a 128` | Audio bitrate in kbps. Lowering this leaves more bitrate for video at the same target file size. |
| `-c`, `--codec` | `x264` | `-c hevc_nvenc` | Video codec profile, ordered from most to least compatible: `x264`, `h264_nvenc`, `h264_amf`, `h264_vaapi`, `h264_videotoolbox`, `x265`, `hevc_nvenc`, `hevc_amf`, `hevc_videotoolbox`, `vp9`, `av1`, `av1_nvenc`, `av1_amf`, `av1_vaapi`. AMF codecs are offered on Windows, VA-API on Linux, and VideoToolbox on macOS. See [Notes on Codec Selection](#notes-on-codec-selection). |
| `-r`, `--resolution` | off | `-r 1280x720`<br>`-r 720`<br>`-r 50%` | Scale the output video. Pass `WIDTHxHEIGHT`, a target height (`720`), or a percentage of the height (`50%`). Heights and percentages preserve the aspect ratio automatically. With `-x`, both apply to the cropped area. |
| `-x`, `--crop` | off | `-x 440x0x2560x1440` | Crop before encoding as `XxYxWxH` (left offset, top offset, width, height in pixels). Runs before `-r`. See the [Detailed Example](#detailed-example). |
| `-f`, `--framerate` | off | `-f 30` | Output frame rate (FPS). Values higher than the input video's FPS keep the original frame rate. |
| `--from` | start of video | `--from 00:01:00`<br>`--from 75%` | Start time as a timestamp (`HH:MM:SS` or `MM:SS`), plain seconds (`90`), or percentage (`75%`). Timestamps and seconds support milliseconds (e.g. `00:01:30.250` or `90.25`). |
| `--to` | end of video | `--to 00:01:20`<br>`--to 95%` | End time in the same formats as `--from`. |
| `--filename-times` | `false` | `--filename-times` | Parse start and optional end timestamps from the input filename. See [File Name Formatting](#file-name-formatting). |
| `--approx` | `false` | `--approx` | Approximate the target size: encode once and do not retry if the output lands over the target. |
| `--dry-run` | `false` | `--dry-run` | Print the FFmpeg commands for the first attempt and exit without encoding. Ignored with `--web`. |
| `-an`, `--no-audio` | `false` | `-an` | Leave audio out of the output. To re-enable audio over a config setting, pass `--no-audio=false`. |
| `--amix` | `false` | `--amix` | Mix selected audio streams into one output track. When off, only the first selected audio track is kept. |
| `--amix-normalize` | `false` | `--amix-normalize` | Normalize volume levels when mixing audio. Implies `--amix`. |
| `--astreams` | all | `--astreams "0,1"` | Comma-separated list of 0-based audio stream positions to include. Mixed when `--amix` is on; otherwise only the first selected stream is kept. |
| `-v`, `--verbose` | `false` | `-v` | Enable verbose FFmpeg logging for debugging. |
| `--config` | off | `--config config.json` | Path to a JSON file containing saved settings. Explicit CLI flags always override config values. See [JSON Configuration](#json-configuration). |
| `--no-config` | `false` | `--no-config` | Skip loading any default configuration file. Cannot be combined with `--config`. |
| `--web` | `false` | `--web` | Launch the local Web UI in your browser. See [Web UI](#web-ui). |
| `-p`, `--port` | OS-assigned free port | `-p 5333` | Port for the local Web UI server. Falls back to an available port if taken. |

### File Name Formatting

Enable this feature with `--filename-times` so you can trim a clip just by renaming the file:

1. `000020.mp4` — trims and compresses from `00:00:20` to the end of the clip.
2. `000020-000145.mp4` — trims and compresses from `00:00:20` to `00:01:45`.
3. `SomethingElse.mp4` — compresses the entire video if the first six characters aren't numeric.

### JSON Configuration

If you reuse the same settings often, save them in a JSON configuration file and pass `--config my-config.json`. Any flag you pass explicitly on the command line takes precedence over the JSON file, even when it matches a built-in default. Config files can also reference another config via `"config": "base.json"`, with the outer file winning.

By default, `ff4d` checks your OS user configuration directory (via Go's `os.UserConfigDir()`) for `ffmpeg4discord/ffmpeg4discord.json`:

| Windows | Linux | macOS |
|---|---|---|
| `%APPDATA%\ffmpeg4discord\ffmpeg4discord.json` | `$XDG_CONFIG_HOME/ffmpeg4discord/ffmpeg4discord.json` (or `~/.config/ffmpeg4discord/ffmpeg4discord.json`) | `~/Library/Application Support/ffmpeg4discord/ffmpeg4discord.json` |

`ff4d` logs the path it checked when starting up. Pass `--no-config` to ignore the default config file.

#### Example JSON File Configuration

```json
{
    "target_filesize": 10.0,
    "resolution": "1280x720",
    "codec": "vp9",
    "to": "00:00:40"
}
```

```bash
ff4d --config my-config.json my-video.mp4
```

### Seeing the FFmpeg Commands

When an encode finishes, `ff4d` prints the equivalent plain FFmpeg commands, and the Web UI displays them in the completion banner. Two-pass encodes show two commands because FFmpeg runs a stats pass followed by the output pass. Use `--dry-run` to preview the commands without encoding.

## Detailed Example

```bash
ff4d \
    -x 440x0x2560x1440 \
    -r 1920x1080 \
    -s 50 \
    -a 48 \
    -o D:/shadowplay/ \
    --filename-times \
    000050-000145.mp4
```

This turns a 3440x1440 ultrawide recording into a standard 16:9 1080p clip:

- **Trim:** Keeps `00:00:50` to `00:01:45`, read from the [file name](#file-name-formatting) via `--filename-times`.
- **Crop (`-x`):** Keeps the centered 2560x1440 16:9 region (`(3440 - 2560) / 2 = 440` left offset, `0` top offset).
- **Scale (`-r`):** Scales the cropped 2560x1440 region down to 1920x1080 (`-r 1080` or `-r 75%` produce the same result).
- **Size and audio:** Targets 50 MiB (`-s`) with 48 kbps audio (`-a`) and writes to `D:/shadowplay/` (`-o`).

![A 3440x1440 frame with a centered 2560x1440 crop and 440 pixels cut off each side, scaled down to 1920x1080](https://raw.githubusercontent.com/zfleeman/ffmpeg4discord/main/docs/crop-example.svg)

## Web UI

Launch the built-in local Web UI by adding `--web`:

```bash
ff4d -r 1280x720 -s 20 --web cool_clip.mp4
```

`ff4d` starts an HTTP server bound strictly to `127.0.0.1` and opens your default browser. Any flags you pass on the command line pre-fill the web form. You can scrub the video player, click **Set Start Time** / **Set End Time**, preview your selection, inspect live bitrate estimates, and track encoding progress pass-by-pass even if you close and reopen the tab. Press `Ctrl+C` in the terminal to stop the server and cleanly cancel any in-progress encode.

## Sample Batch File (Windows)

Windows users can drag and drop video files onto a `.bat` file to launch `ff4d` with preset flags:

```batch
@echo off
set filename=%1
ff4d -o "C:/output/folder/" --web %filename%
pause
```

## Notes on Codec Selection

Different codecs trade off quality, encode speed, and playback compatibility across devices, browsers, and Discord embeds:

- **`x264` (H.264, CPU)** — General-purpose default with the widest playback compatibility.
- **`h264_nvenc` / `h264_amf` / `h264_vaapi` / `h264_videotoolbox` (H.264, GPU)** — Hardware-accelerated H.264 (NVIDIA, AMD Windows, AMD/Intel Linux VA-API, macOS VideoToolbox). Faster than `x264` with the same broad playback compatibility.
- **`x265` / `hevc_nvenc` / `hevc_amf` / `hevc_videotoolbox` (HEVC)** — Typically 25–50% more efficient than H.264, tagged `hvc1` for Apple compatibility, though older browsers may not play HEVC inline. `hevc_vaapi` is intentionally omitted due to Mesa AMD driver QP mismatches with `hvc1`.
- **`vp9` (VP9, CPU, `.webm`)** — Strong compression and good browser support; outputs `.webm` with Opus audio.
- **`av1` / `av1_nvenc` / `av1_amf` / `av1_vaapi` (AV1, `.mp4`)** — Best compression efficiency; hardware AV1 requires RTX 40-series, RX 7000-series, or Intel Arc/Core Ultra GPUs and FFmpeg 6.0+.

Hardware encoders run single-pass (they ignore FFmpeg two-pass stats files) with quality-focused presets (`p7` on NVENC, `quality` on AMF, `VBR` on VA-API). Software encoders run two passes and reuse the first pass's stats if a retry is needed to get under the target file size.

## HDR Video

HDR clips (HDR10, Dolby Vision PQ, and HLG) are automatically tone-mapped to SDR BT.709 when your `ffmpeg` build supports `zscale` (`--enable-libzimg`) or is FFmpeg 8.0+. Because tone mapping runs on the CPU, HDR encodes take roughly twice as long even with a GPU encoder. If your `ffmpeg` lacks both, `ff4d` logs a warning and encodes without tone mapping.

## License

Copyright (C) 2024 Zach Fleeman. `ffmpeg4discord` is licensed under the [GNU General Public License v3.0 or later](LICENSE).
