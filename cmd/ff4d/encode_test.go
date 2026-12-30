package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain lets this test program stand in for ffmpeg. useFakeFFmpeg puts a copy of it on the PATH under that name,
// and when ff4d starts the copy, it acts like ffmpeg instead of running the tests.
func TestMain(m *testing.M) {
	if folder := os.Getenv("FF4D_FAKE_FFMPEG"); folder != "" {
		os.Exit(fakeFFmpeg(folder, os.Args[1:]))
	}
	code := m.Run()
	os.RemoveAll(fakeProgramFolder())
	os.Exit(code)
}

// fakeProgramFolder makes the folder with the fake ffmpeg in it. It's only made once, because macOS and Windows scan
// a new program the first time it runs, which would slow down every test.
var fakeProgramFolder = sync.OnceValue(func() string {
	folder, err := os.MkdirTemp("", "fake-ffmpeg-")
	if err != nil {
		panic(err)
	}
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(folder, name), program, 0o755); err != nil {
		panic(err)
	}
	return folder
})

// fakeRun is what the fake ffmpeg should do each time it writes a video.
type fakeRun struct {
	MiB  float64 // how large a file to write
	Fail bool    // write half a file, then exit with an error
	Hang bool    // write half a file, then wait to be stopped
}

// fakeFFmpeg records its arguments in folder/log and follows the next step in folder/plan.json.
func fakeFFmpeg(folder string, args []string) int {
	log, _ := os.OpenFile(filepath.Join(folder, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	line, _ := json.Marshal(args)
	fmt.Fprintf(log, "%s\n", line)
	log.Close()

	fmt.Print("frame=0\nout_time_us=N/A\nprogress=continue\nframe=60\nout_time_us=1500000\nprogress=continue\n")
	output := args[len(args)-1]
	if output == os.DevNull {
		return 0 // a first pass
	}

	var runs []fakeRun
	data, _ := os.ReadFile(filepath.Join(folder, "plan.json"))
	json.Unmarshal(data, &runs)
	next := runs[0]
	data, _ = json.Marshal(runs[1:])
	os.WriteFile(filepath.Join(folder, "plan.json"), data, 0o644)

	os.WriteFile(output, make([]byte, int(next.MiB*bytesPerMiB)), 0o644)
	if next.Hang {
		time.Sleep(time.Minute)
	}
	if next.Fail {
		return 1
	}
	return 0
}

// useFakeFFmpeg replaces ffmpeg for one test. The returned function gives the arguments of every run so far.
func useFakeFFmpeg(t *testing.T, runs ...fakeRun) (calls func() [][]string) {
	t.Helper()
	folder := t.TempDir()
	data, err := json.Marshal(runs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "plan.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeProgramFolder())
	t.Setenv("FF4D_FAKE_FFMPEG", folder)
	t.Setenv("GORACE", "atexit_sleep_ms=0") // with -race, every program waits a second before it exits

	return func() [][]string {
		data, err := os.ReadFile(filepath.Join(folder, "log"))
		if err != nil {
			t.Fatal(err)
		}
		var calls [][]string
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var args []string
			if err := json.Unmarshal([]byte(line), &args); err != nil {
				t.Fatal(err)
			}
			calls = append(calls, args)
		}
		return calls
	}
}

// checkCleanup fails the test if ff4d leaves its stats folder behind.
func checkCleanup(t *testing.T) {
	t.Helper()
	fakeProgramFolder() // made before the temporary folder changes, since other tests use it too
	folder := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} { // the first is for macOS and Linux
		t.Setenv(name, folder)
	}
	t.Cleanup(func() {
		if left, _ := filepath.Glob(filepath.Join(folder, "ff4d-*")); len(left) > 0 {
			t.Errorf("left %v behind", left)
		}
	})
}

// encodePlan plans a 20-second encode of the baseline's game clip, saved in a temporary folder.
func encodePlan(t *testing.T, codecName string) *plan {
	t.Helper()
	p, err := newPlan(gameClip(t), settings{
		targetMiB: 10, audioKbps: 96, codec: codecName, from: "10", to: "30", output: filepath.Join(t.TempDir(), "small.mp4"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// valueOf returns the argument after an option.
func valueOf(t *testing.T, args []string, option string) string {
	t.Helper()
	i := slices.Index(args, option)
	if i == -1 {
		t.Fatalf("no %s in %q", option, args)
	}
	return args[i+1]
}

func TestEncodeRetriesUntilItFits(t *testing.T) {
	checkCleanup(t)
	calls := useFakeFFmpeg(t, fakeRun{MiB: 12.5}, fakeRun{MiB: 10.01}, fakeRun{MiB: 9.5})
	p := encodePlan(t, "x264")

	var seen []string
	done, err := encode(t.Context(), p, false, func(now progress) {
		seen = append(seen, fmt.Sprintf("%d %s %v %.2f", now.attempt, now.pass, now.done, now.lastSizeMiB))
	})
	if err != nil {
		t.Fatal(err)
	}
	if done.path != p.output || done.sizeMiB != 9.5 || len(done.commands) != 2 {
		t.Errorf("unexpected result %+v", done)
	}

	// One first pass, then three second passes that reuse its stats
	runs := calls()
	var kinds, stats []string
	for _, args := range runs {
		kinds = append(kinds, valueOf(t, args, "-pass"))
		stats = append(stats, valueOf(t, args, "-passlogfile"))
	}
	if got := strings.Join(kinds, " "); got != "1 2 2 2" {
		t.Errorf("got passes %s, want 1 2 2 2", got)
	}
	if len(slices.Compact(stats)) != 1 {
		t.Errorf("the passes used different stats: %q", stats)
	}

	// 10/12.5 cuts the target to 8 MiB. 10.01 is barely over, so the smallest step makes the next one 7.84 MiB.
	for i, target := range []float64{10, 10, 8, 7.84} {
		want, err := p.videoBitrate(target)
		if err != nil {
			t.Fatal(err)
		}
		if got := valueOf(t, runs[i], "-b:v"); got != strconv.Itoa(want) {
			t.Errorf("run %d: got bitrate %s, want %d", i+1, got, want)
		}
	}

	want := "1 first 0s 0.00,1 first 1.5s 0.00,1 second 0s 0.00,1 second 1.5s 0.00," +
		"2 second 0s 12.50,2 second 1.5s 12.50,3 second 0s 10.01,3 second 1.5s 10.01"
	if got := strings.Join(seen, ","); got != want {
		t.Errorf("got progress %s, want %s", got, want)
	}
}

func TestPrintProgress(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = file
	t.Cleanup(func() {
		os.Stderr = stderr
		file.Close()
	})

	printProgress(progress{attempt: 1, pass: "second"}, 10)
	printProgress(progress{attempt: 1, pass: "second", done: time.Second}, 10) // only the start of a pass gets a line
	printProgress(progress{attempt: 2, pass: "second", lastSizeMiB: 12.5}, 10)

	got, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	want := "Second pass: writing the video\n" +
		"Too big: The output is 12.50 MiB, which is over the target of 10 MiB. Trying again at a lower bitrate.\n" +
		"Second pass: writing the video\n"
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestApproxKeepsTheFirstEncode(t *testing.T) {
	calls := useFakeFFmpeg(t, fakeRun{MiB: 12})
	done, err := encode(t.Context(), encodePlan(t, "x264"), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if done.sizeMiB != 12 || len(calls()) != 2 {
		t.Errorf("got %g MiB after %d runs, want 12 after 2", done.sizeMiB, len(calls()))
	}
}

func TestHardwareCodecsUseOnePass(t *testing.T) {
	calls := useFakeFFmpeg(t, fakeRun{MiB: 11}, fakeRun{MiB: 9})
	done, err := encode(t.Context(), encodePlan(t, "h264_nvenc"), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(done.commands) != 1 || len(calls()) != 2 {
		t.Errorf("got %d commands and %d runs, want 1 and 2", len(done.commands), len(calls()))
	}
	if slices.Contains(calls()[0], "-pass") {
		t.Error("a hardware encoder was given a pass number")
	}
}

func TestEncodeGivesUpWhenNothingFits(t *testing.T) {
	runs := make([]fakeRun, 20)
	for i := range runs {
		runs[i].MiB = 40 // four times too big, whatever the bitrate
	}
	useFakeFFmpeg(t, runs...)
	p := encodePlan(t, "x264")
	_, err := encode(t.Context(), p, false, nil)
	if err == nil || !strings.Contains(err.Error(), "couldn't get this clip under 10.00 MiB") {
		t.Errorf("got error %v", err)
	}
	if _, err := os.Stat(p.output); !os.IsNotExist(err) {
		t.Error("left a video that's over the target")
	}
}

func TestFailedEncode(t *testing.T) {
	checkCleanup(t)
	for _, test := range []struct {
		codec, hint string
		fileExisted bool
	}{
		{codec: "x264"},
		{codec: "h264_nvenc", hint: "needs a matching GPU"},
		{codec: "x264", fileExisted: true},
	} {
		t.Run(fmt.Sprintf("%s, file existed: %v", test.codec, test.fileExisted), func(t *testing.T) {
			useFakeFFmpeg(t, fakeRun{MiB: 1, Fail: true})
			p := encodePlan(t, test.codec)
			if test.fileExisted {
				if err := os.WriteFile(p.output, []byte("older video"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := encode(t.Context(), p, false, nil)
			if err == nil || !strings.Contains(err.Error(), "ffmpeg -ss") || !strings.Contains(err.Error(), test.hint) {
				t.Errorf("the error should have the command and %q, got: %v", test.hint, err)
			}
			if _, err := os.Stat(p.output); os.IsNotExist(err) == test.fileExisted {
				t.Errorf("output exists: %v, want %v", err == nil, test.fileExisted)
			}
		})
	}
}

func TestStoppingAnEncode(t *testing.T) {
	checkCleanup(t)
	useFakeFFmpeg(t, fakeRun{MiB: 1, Hang: true})
	p := encodePlan(t, "x264")
	ctx, stop := context.WithCancel(t.Context())
	started := time.Now()
	_, err := encode(ctx, p, false, func(now progress) {
		if now.pass == "second" && now.done > 0 {
			stop() // like pressing Ctrl+C partway through
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got error %v, want context.Canceled", err)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Errorf("took %v to stop", took)
	}
	if _, err := os.Stat(p.output); !os.IsNotExist(err) {
		t.Error("left half a video behind")
	}
}

func TestMissingFFmpeg(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, encodeErr := encode(t.Context(), encodePlan(t, "x264"), false, nil)
	_, probeErr := readVideo("clip.mp4")
	for program, err := range map[string]error{"ffmpeg": encodeErr, "ffprobe": probeErr} {
		if err == nil || !strings.Contains(err.Error(), program+" isn't installed") || !strings.Contains(err.Error(), "install ffmpeg") &&
			!strings.Contains(err.Error(), "install Gyan.FFmpeg") {
			t.Errorf("%s: got error %v, want how to install it", program, err)
		}
	}
}

func TestOutputCannotBeTheVideoItself(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, []byte("the original"), 0o644); err != nil {
		t.Fatal(err)
	}
	v := gameClip(t)
	v.path = path
	if _, err := newPlan(v, settings{targetMiB: 10, codec: "x264", output: path}); err == nil {
		t.Error("ff4d would overwrite the original video")
	}
}

// makeVideo makes three seconds of test video with the real ffmpeg. `go test -short` skips the tests that need it.
func makeVideo(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping real encodes with -short")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI has to have ffmpeg, or this test would never run")
		}
		t.Skip("ffmpeg isn't installed")
	}

	// The quote and space check that odd file names work, and the noise makes the video hard to compress.
	source := filepath.Join(t.TempDir(), "it's a clip.mkv")
	makeSource := exec.Command("ffmpeg", "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30:duration=3,noise=alls=40:allf=t",
		"-f", "lavfi", "-i", "sine=duration=3", "-f", "lavfi", "-i", "sine=frequency=880:duration=3",
		"-map", "0", "-map", "1", "-map", "2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "18", "-c:a", "aac", source)
	if output, err := makeSource.CombinedOutput(); err != nil {
		t.Fatalf("couldn't make the test video: %v\n%s", err, output)
	}
	return source
}

// TestRealEncode runs the real ffmpeg on two seconds of the test video.
func TestRealEncode(t *testing.T) {
	source := makeVideo(t)
	for _, codecName := range []string{"x264", "x265", "vp9"} {
		t.Run(codecName, func(t *testing.T) {
			t.Parallel()
			v, err := readVideo(source)
			if err != nil {
				t.Fatal(err)
			}
			p, err := newPlan(v, settings{
				targetMiB: 0.2, audioKbps: 48, codec: codecName, from: "0.5", to: "2.5", mix: true,
				crop: "0x0x480x360", resolution: "50%", frameRate: 15, output: filepath.Join(t.TempDir(), "it's small"),
				mono: codecName == "vp9",
			})
			if err != nil {
				t.Fatal(err)
			}
			done, err := encode(t.Context(), p, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			small, err := readVideo(done.path)
			if err != nil {
				t.Fatal(err)
			}
			if small.sizeMiB >= 0.2 {
				t.Errorf("got %.3f MiB, want less than 0.2", small.sizeMiB)
			}
			if small.width != 240 || small.height != 180 || small.fps != 15 || len(small.audio) != 1 {
				t.Errorf("got %dx%d at %d fps with %d audio tracks, want 240x180 at 15 with 1",
					small.width, small.height, small.fps, len(small.audio))
			}
			channels := "channels: 2"
			if p.settings.mono {
				channels = "channels: 1"
			}
			if audio := small.details[len(small.details)-1]; !slices.Contains(audio.Fields, channels) {
				t.Errorf("want %q in the audio's details, got %q", channels, audio.Fields)
			}
			if off := (small.duration - 2*time.Second).Abs(); off > 150*time.Millisecond {
				t.Errorf("got a length of %v, want 2s", small.duration)
			}
		})
	}
}
