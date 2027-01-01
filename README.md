# ffmpeg4discord (`ff4d`) -- Target File Size Video Compression for Discord with FFmpeg
[![Latest release](https://img.shields.io/github/v/release/zfleeman/ffmpeg4discord)](https://github.com/zfleeman/ffmpeg4discord/releases/latest)

`ff4d` is a free video compressor for Discord that runs on your own computer. It shrinks a video to fit under Discord's 20 MB upload limit, or any other file size you choose. It is especially useful for quickly preparing large game clips (such as NVIDIA ShadowPlay or OBS recordings) for upload, without needing a visual editor.

It runs FFmpeg for you, including the 2-pass encoding workflow, and has options for cropping, scaling, trimming, and mixing audio tracks. If you'd rather click than type, it has a [web UI](#web-ui) too.

## Installation

**Windows:** install it with [winget](https://learn.microsoft.com/windows/package-manager/winget/), which comes with Windows 11 and most Windows 10 PCs.

```
winget install zfleeman.ff4d
```

**macOS or Linux:** install it with [Homebrew](https://brew.sh).

```
brew install zfleeman/tap/ff4d
```

Both commands install FFmpeg too. winget adds its own copy even if you already have FFmpeg. Open a new terminal window afterward, and check that it worked with `ff4d --version`.

**Windows without winget:** run this in PowerShell or Command Prompt. It runs [a short script](packaging/install.ps1) that puts `ff4d` in `%LOCALAPPDATA%\Programs\ff4d` and adds that folder to your PATH. The script uses winget to install FFmpeg, so without winget you need to [install FFmpeg](https://ffmpeg.org/download.html) yourself.

```
powershell -c "irm https://github.com/zfleeman/ffmpeg4discord/releases/latest/download/install.ps1 | iex"
```

You can also download `ff4d` from the [releases page](https://github.com/zfleeman/ffmpeg4discord/releases/latest). It's a single file, so put it in any folder on your PATH. If you do it this way, you need to [install FFmpeg](https://ffmpeg.org/download.html) yourself. Go users can run `go install github.com/zfleeman/ffmpeg4discord/cmd/ff4d@latest`.

> **NOTE:** `ff4d` relies on the external FFmpeg program, and updates to FFmpeg may cause unexpected errors; please raise an issue if you encounter any problems.

### Updating and Uninstalling

| Installed with | Update | Uninstall |
|---|---|---|
| winget | `winget upgrade zfleeman.ff4d` | `winget uninstall zfleeman.ff4d` |
| Homebrew | `brew update && brew upgrade ff4d` | `brew uninstall ff4d` |
| The PowerShell script | Run the install command again | `Remove-Item -Recurse "$env:LOCALAPPDATA\Programs\ff4d"` in PowerShell |

On Windows, FFmpeg stays installed. If you don't need it for anything else, run `winget uninstall Gyan.FFmpeg`.

**Switching from the script to winget?** Uninstall the script's copy first. Otherwise you'll have both, and your terminal will keep running the script's copy.

### Moving from the Python version

`ff4d` used to be a Python package. It's now a single program that doesn't need Python, and a few things changed:

- **Uninstall the old one first** with `pip uninstall ffmpeg4discord`, or `uv tool uninstall ffmpeg4discord` if you installed it with uv. Both versions are named `ff4d`, so your terminal might keep running the old one. If `ff4d --version` still shows an old version, run `where.exe ff4d` on Windows or `which -a ff4d` on macOS and Linux to find the other copies.
- **Flags go before the video:** `ff4d -s 20 clip.mp4`, not `ff4d clip.mp4 -s 20`. If you forget, `ff4d` shows you the right order.
- **Turn off a yes/no flag with `=false`:** `--amix=false`, not `--no-amix`.
- **The default config file has a new name and location.** See [JSON Configuration](#json-configuration).

If you use `TwoPass()` in your own Python code, the last Python version is still on [PyPI](https://pypi.org/project/ffmpeg4discord/).

## Usage

Use `ff4d` in your favorite terminal like this:

```
ff4d [optional-flags] path-to-file.mp4
```

This command tries to compress the whole video file down to an output file size of 20 MiB:

```
ff4d -s 20 cool_clip.mp4
```

This will trim a 20 second section out of `cool_clip.mp4` starting at 10 seconds in and ending at 30 seconds. The output will be less than 20 MiB. [More on the optional flags](#optional-flags).

```
ff4d -s 20 --from 00:00:10 --to 00:00:30 cool_clip.mp4
```

I've had a good time using this command with a Batch file on Windows. Refer to the [Sample Batch File](#sample-batch-file) section for more information.

### Optional Flags

Flags go before the video. Run `ff4d -h` to see this list in your terminal.

> **Yes/no flags** can be turned off with `=false`, e.g. `--amix=false`. That's handy when your [config file](#json-configuration) turns one on.

| Flag | Default | Example | Description |
|---|---|---|---|
| `-o`<br>`--output` | current working directory | `-o "C:/Users/zflee/A Folder"`<br>`-o "C:/Users/zflee/Desktop/A Folder/filename.mp4"` | Output directory **or** full output filename. If you provide a directory, `ff4d` will generate a timestamped filename. If you provide a filename, `ff4d` will use it (and will correct the extension if it doesn’t match the selected codec). |
| `-s`<br>`--target-filesize` | 20 | `-s 50` | Target output file size in MiB. The encoder will iterate until it gets under this size (unless `--approx` is used). |
| `-a`<br>`--audio-br` | 96 | `-a 128` | Audio bitrate in kbps. Lowering this allows a slightly higher video bitrate for the same target file size. |
| `-c`<br>`--codec` | x264 | `-c hevc_nvenc` | Video "codec profile". These aren't 1:1 titles with the FFmpeg codec choices, because modern codecs require more tweaking for encoding performance, so I've setup a profile for `vp9` and `av1` speed. Options are ordered from "most compatible" to "least compatible": `x264`, `h264_nvenc`, `h264_amf`, `h264_vaapi`, `h264_videotoolbox`, `x265`, `hevc_nvenc`, `hevc_amf`, `hevc_videotoolbox`, `vp9`, `av1`, `av1_nvenc`, `av1_amf`, `av1_vaapi`. The AMF codecs are only offered on Windows, VA-API on Linux, and VideoToolbox on macOS. NVENC is offered on Windows and Linux. See [Notes on Codec Selection](#notes-on-codec-selection) for more information. |
| `-r`<br>`--resolution` | off | `-r 1280x720`<br>`-r 720`<br>`-r 50%` | Scale the output video. Give `WIDTHxHEIGHT`, just a height (`720`), or a percentage of the height (`50%`). A height or percentage keeps the aspect ratio and picks the width for you. With `--crop`, both apply to the cropped area. |
| `-x`<br>`--crop` | No default | `-x 440x0x2560x1440` | Crop the input before encoding. The format is four numbers joined by `x`: the left offset, top offset, width, and height of the area to keep, in pixels. The crop runs before `--resolution`. See the [Detailed Example](#detailed-example). |
| `-f`<br>`--framerate` | off | `-f 30` | Output frame rate (FPS). If you specify a value higher than the input video’s FPS, the original FPS will be kept. |
| `--from` | No default | `--from 00:01:00`<br>`--from 75%` | Start time for trimming the input, as a timestamp (`HH:MM:SS` or `MM:SS`), seconds (`90`), or a percentage of the video's length. Timestamps and seconds can include milliseconds, e.g. `00:01:30.250` or `90.25`. Percentages work well in a config file because they adjust to each clip. |
| `--to` | No default | `--to 00:01:20`<br>`--to 95%` | End time for trimming the input, in the same formats as `--from`. |
| `--filename-times` | false | `--filename-times` | Parse From/To timestamps from the input filename. See [File Name Formatting](#file-name-formatting). |
| `--approx` | false | `--approx` | Approximate the target size: encode once and **do not** loop to get under the target. |
| `--dry-run` | false | `--dry-run` | Print the FFmpeg commands for the first encode attempt and exit without encoding. Ignored with `--web`. |
| `-an`<br>`--no-audio` | false | `-an` | Do not include any audio stream in the output. (Overrides `--amix` / `--astreams` / `--mono`.) To turn audio back on after setting this in a config file, use `--no-audio=false`. |
| `--amix` | false | `--amix` | Mix all (selected) audio streams into one output track. When off, only the default/first audio track is used. |
| `--amix-normalize` | false | `--amix-normalize` | When mixing audio, normalize volume levels. Specifying this implies `--amix`. |
| `--astreams` | all | `--astreams "0,1"` | Comma-separated list of **0-based audio stream positions** to include. When used with `--amix`, those streams will be mixed; otherwise, only the first selected stream is kept. |
| `--mono` | false | `--mono` | Mix the audio down to one channel. This doesn't leave more room for video by itself, because `-a` still sets the audio bitrate. Mono needs less bitrate than stereo to sound good, so try it with a lower one, e.g. `--mono -a 48`. |
| `-v`<br>`--verbose` | false | `--verbose` | Enable verbose FFmpeg logging (useful for debugging). |
| `--config` | off | `--config config.json` | Path to a JSON file containing a saved configuration. When a setting is provided by both JSON and CLI flags, the CLI flag wins. See [JSON Configuration](#json-configuration). |
| `--no-config` | off | `--no-config` | Ignore the default configuration file. See [JSON Configuration](#json-configuration). |
| `--web` | false | `--web` | Launch the Web UI for this job. See [Web UI](#web-ui). |
| `-p`<br>`--port` | any free port | `-p 5333` | Run the Web UI on a specific port. |
| `--version` | | `--version` | Print the version. |
| `-h`<br>`--help` | | `-h` | Print every flag, with examples. |

### File Name Formatting

Enable this feature with `--filename-times`. You can edit the name of your video file if you need to trim it to a specific section. Here are a few examples.

1) `000020.mp4`
    - This trims and compresses the video from 00:00:20 to the end of the clip.
2) `000020-000145.mp4`
    - This trims and compresses the video from 00:00:20 to 00:01:45.
3) `SomethingElse.mp4`
    - Compresses the entire video if the first six characters of the file's name aren't numeric.

### JSON Configuration

If your encoding job uses the same settings consistently, you can simplify your workflow by referencing a JSON configuration file instead of specifying multiple command-line arguments. This feature was designed for advanced users or "workflow people."

When using both a JSON configuration file and command-line flags, the **command-line flag values take precedence** over the values defined in the JSON. For example, if `"target_filesize"` is specified in the JSON file and you include the `--target-filesize` (or `-s`) flag in your command, the command-line value will be used.

If you supply a configuration JSON file, include only the settings that differ from the [default values](#optional-flags). Any omitted values will automatically use their defaults.

If you save your settings in this file, `ff4d` uses them every time:

| Windows | Linux | macOS |
|---|---|---|
| `%AppData%\ff4d\config.json` | `~/.config/ff4d/config.json` | `~/Library/Application Support/ff4d/config.json` |

`ff4d` tells you when it finds one, and `ff4d -h` shows the exact location on your computer. Skip it for one run with `--no-config`.

The settings have the same names as the long flags, with underscores instead of dashes: `--target-filesize` becomes `"target_filesize"`.

#### Example JSON File Configuration

Create a new plain text JSON file (`my-config.json`) structured like this:

```json
{
    "target_filesize": 10.0,
    "resolution": "1280x720",
    "codec": "vp9",
    "to": "00:00:40"
}
```

And then you would call `ff4d` like this:

```bash
ff4d --config my-config.json my-video.mp4
```

### Seeing the FFmpeg Commands

When an encode finishes, `ff4d` prints what the job looks like as plain FFmpeg commands, and the Web UI shows them in its finished banner. It's a look at the work `ff4d` does for you, and a starting point if you ever want to write your own FFmpeg commands. Two-pass encodes show two commands because FFmpeg runs twice: the first pass writes a log file that the second pass reads. Add `--dry-run` to see the commands without encoding anything, or save them with `ff4d --dry-run clip.mp4 > commands.txt`.

## Detailed Example

```
ff4d -x 440x0x2560x1440 \
    -r 1920x1080 \
    -s 50 \
    -a 48 \
    -o D:/shadowplay/ \
    --filename-times \
    000050-000145.mp4
```

This example takes a 3440x1440 ultrawide recording and turns it into a normal 16:9 1080p video.

- **Trim:** It keeps 00:00:50 to 00:01:45, read from the [file name](#file-name-formatting) because of `--filename-times`.
- **Crop (`-x`):** It keeps a 2560x1440 area from the middle of the frame. 2560x1440 is the widest 16:9 area that fits in 1440 pixels of height. To center it, the left offset is the leftover width split in half: (3440 − 2560) / 2 = 440. The top offset is 0 because the crop uses the full height.
- **Scale (`-r`):** It shrinks the cropped 2560x1440 area to 1920x1080. Both are 16:9, so nothing gets stretched. `-r 1080` or `-r 75%` would do the same job, since both keep the crop's aspect ratio.
- **Size and audio:** The output will be under 50 MiB (`-s`) with 48k audio (`-a`), which will probably sound terrible. The file is saved in `D:/shadowplay/` (`-o`).

![A 3440x1440 frame with a centered 2560x1440 crop and 440 pixels cut off each side, scaled down to 1920x1080](https://raw.githubusercontent.com/zfleeman/ffmpeg4discord/main/docs/crop-example.svg)

The same math works for any input. For a 5120x1440 "super ultrawide" recording, the offset is (5120 − 2560) / 2 = 1280, so use `-x 1280x0x2560x1440`.

## Web UI

The web UI can be activated by adding `--web` to your `ff4d` call.

```
ff4d -r 1280x720 -s 20 --web cool_clip.mp4
```

That command will spin up a small web server on your local machine and launch a rendered webpage with the video as the centerpiece. The flags you provide to `ff4d` will fill in the defaults for the form. You can override/replace the values with the web form. The server only accepts connections from your own computer, so you can't open the page from another device.

You can drag the video playhead to different portions of the video and click the "Set Start/End Time" buttons to specify the section of the video you want to be clipped out. You can also use the range sliders underneath the buttons if you prefer. A "Preview Selection" button is provided for your convenience, and it does what it sounds like.

When you click Encode, a progress bar shows each pass as it runs. The encode keeps going if you close the tab, and opening the page again shows its progress or its result. One encode runs at a time.

https://github.com/zfleeman/ffmpeg4discord/assets/1808564/ff323bcb-4747-437b-808f-ce48b8c269ce

Note that the server doesn't automatically shut down. Press Ctrl+C in the terminal window where it's running, or close that window.

## Sample Batch File

To enable "drag and drop" functionality, Windows users can create a `.bat` file with the following code snippet. Once the file is created, you can drag and drop any `.mp4` file on top of it, and it will run with the flags specified in the "[Optional Flags](#optional-flags)" section. This example is a Batch file that will launch the web UI.

```batch
@echo off
ff4d -o "C:/output/folder/" --web %1
PAUSE
```

## Notes on Codec Selection

Different codecs have different trade-offs in terms of quality, speed, file size, and compatibility. “Compatibility” here refers to how widely a format can be played across devices, browsers, operating systems, and media players without requiring special software or recent hardware.

- **`x264` (H.264, CPU)**
  General‑purpose default. Produces H.264 video that is widely supported across virtually all modern devices, browsers, and players. Good balance of quality, speed, and compatibility.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/Encode/H.264)

- **`h264_nvenc` (H.264, NVENC GPU)**
  Hardware‑accelerated H.264 using an NVIDIA GPU. Typically faster than `x264` with slightly lower quality at the same bitrate. Compatibility of the output files is essentially the same as `x264`; the difference is how the video is encoded, not how it is played.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#NVENC)

- **`h264_amf` (H.264, AMD GPU, Windows only)**
  Hardware‑accelerated H.264 using an AMD GPU. Faster than `x264`, with the same playback compatibility. Only offered on Windows.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#AMDUVDVCE)

- **`h264_vaapi` (H.264, VA-API GPU, Linux only)**
  Hardware‑accelerated H.264 using an AMD or Intel GPU through VA-API. Faster than `x264`, with the same playback compatibility. Only offered on Linux. Some distributions ship Mesa without H.264 encoding, like Fedora, where `mesa-va-drivers-freeworld` from RPM Fusion adds it back; `vainfo` lists what your driver can encode. There is no `hevc_vaapi`, because Mesa's AMD driver writes HEVC that decodes with errors once it's tagged for Apple players.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/Hardware/VAAPI)

- **`h264_videotoolbox` (H.264, Apple VideoToolbox, macOS only)**
  Hardware‑accelerated H.264 on Macs, including Apple Silicon (M‑series). Much faster than `x264`, with the same playback compatibility. Only offered on macOS.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#VideoToolbox)

- **`x265` (HEVC, CPU)**
  HEVC encoder that can provide approximately 25–50% lower bitrate than H.264 (`x264`) at comparable visual quality. Playback support is more limited than H.264: many newer devices and players support HEVC, but older hardware, some browsers, and certain embeds may not.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/Encode/H.265)

- **`hevc_nvenc` (HEVC, NVENC GPU)**
  Hardware‑accelerated HEVC using an NVIDIA GPU. Similar compression benefits and compatibility characteristics as `x265`, but significantly faster encoding due to GPU offload.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#NVENC)

- **`hevc_amf` (HEVC, AMD GPU, Windows only)**
  Hardware‑accelerated HEVC using an AMD GPU. Similar compression benefits and compatibility as `x265`, but much faster. Only offered on Windows.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#AMDUVDVCE)

- **`hevc_videotoolbox` (HEVC, Apple VideoToolbox, macOS only)**
  Hardware‑accelerated HEVC on Macs. Similar compression benefits and compatibility as `x265`, but much faster. Only offered on macOS.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#VideoToolbox)

Hardware encoders (NVENC, AMF, VA-API, and VideoToolbox) don't support ffmpeg's two-pass encoding, so `ff4d` encodes them in a single pass. This is faster, but the output size is less precise, so `ff4d` may need an extra retry to get under your target. `ff4d` also picks each one's best-quality preset (`p7` for NVENC, `quality` for AMF), since a size-capped clip is short on bits. On a 30-second 1080p60 clip, that adds a few seconds to an NVENC encode, up to about 7 for `hevc_nvenc`.

When an output lands over the target, `ff4d` encodes again at a lower bitrate. Software codecs skip the first pass on these retries and reuse its stats, since only the bitrate changed. On a 10-second 1080p60 game clip, that made a retry about 25% faster with `vp9`, 40% faster with `x264`, and twice as fast with `x265`.

- **`vp9` (VP9, CPU, `.webm`)**
  Produces `.webm` video. VP9 can save about 20–50% bitrate compared to H.264 (`x264`) at similar quality. It is well supported in modern browsers (especially for web streaming) but may have more limited support in older devices, legacy players, and some hardware decoders.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/Encode/VP9)

- **`av1` (AV1, CPU, `.mp4`/`.webm`/`.mkv`/others)**
  AV1 can offer around 30% better compression than VP9 and roughly 50% better than H.264 at comparable quality. However, playback support is still maturing: recent browsers and newer devices increasingly support AV1, but compatibility with older hardware, embedded players, and some software remains limited. Encoding is typically slower than the other options. I have had issues with using this codec to create shorter clips (< 15 seconds). It needs an ffmpeg built with `libaom`. Homebrew's ffmpeg doesn't have it, so this codec fails there with `Unknown encoder 'libaom-av1'`.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/Encode/AV1)

- **`av1_nvenc` (AV1, NVENC GPU)**
  Hardware‑accelerated AV1 using an NVIDIA GPU. It needs an RTX 40‑series card or newer, and ffmpeg 6.0 or newer. The output plays wherever `av1` does, and it encodes in seconds instead of minutes.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#NVENC)

- **`av1_amf` (AV1, AMD GPU, Windows only)**
  Hardware‑accelerated AV1 using an AMD GPU. It needs an RX 7000‑series card or newer, and ffmpeg 6.0 or newer. The output plays wherever `av1` does. Only offered on Windows.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/HWAccelIntro#AMDUVDVCE)

- **`av1_vaapi` (AV1, VA-API GPU, Linux only)**
  Hardware‑accelerated AV1 through VA-API, using an AMD RX 7000‑series card or newer, or an Intel Arc or Core Ultra GPU. It needs ffmpeg 6.1 or newer, and is only offered on Linux. The output plays wherever `av1` does, and it encodes in seconds instead of minutes.
  [FFmpeg trac link](https://trac.ffmpeg.org/wiki/Hardware/VAAPI)

## HDR Video

HDR clips (HDR10, HLG, Dolby Vision) are converted to SDR automatically when your ffmpeg supports it (ffmpeg 8.0+ or a build with `zscale`). The conversion runs on the CPU, so HDR encodes take about twice as long, even with a hardware encoder like NVENC.

The `ffmpeg` that winget installs includes `zscale`, and so do most other Windows and Linux builds. If yours has neither, `ff4d` warns you and encodes without converting, and the output may look washed out. Check with `ffmpeg -version`: you need version 8.0 or newer, or `--enable-libzimg` in the configuration line.

## Working on `ff4d`

You need [Go](https://go.dev/dl/) and FFmpeg. All of the code is in `cmd/ff4d`.

```
go run ./cmd/ff4d -s 20 --from 0:05 --to 0:15 clip.mp4    # try a change
go test ./...                                             # run the tests, including a few short encodes
go test -short ./...                                      # skip the encodes
gofmt -l . && go vet ./...                                # check the style and common mistakes
```

CI runs all of these, and fails if the tests run less than 90% of the code. `go test -cover ./...` shows the number.

The tests compare `ff4d`'s FFmpeg commands with the ones saved in `cmd/ff4d/testdata/baseline`, which came from the last Python version. If you change a command on purpose, update those files too.

## Privacy

`ff4d` runs on your computer and never uploads your videos. [PRIVACY.md](PRIVACY.md) lists the few times it uses the internet.

## Thanks!

Yes, this is a simple collection of FFmpeg tricks that is masquerading as a robust Audio/Video tool. But! I use this nearly every day to quickly share videos with people on various messaging apps that have built-in video players. I don't have to share a link that embeds a video player this way, and I guess that's important to me?

I like working on this! Enjoy!

## License

Copyright (C) 2024 Zach Fleeman. ffmpeg4discord is licensed under the [GNU General Public License v3.0 or later](LICENSE).
