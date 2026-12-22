package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runFF4D runs ff4d with some arguments. It returns what it printed to stdout, which other programs might read.
func runFF4D(t *testing.T, args ...string) (stdout string, err error) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	terminal := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = terminal }()

	runErr := run(t.Context(), args)
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data), runErr
}

func TestRunWithoutAVideo(t *testing.T) {
	for _, test := range []struct{ args, want string }{
		{"", "ff4d [flags] video"},
		{"-h", "ff4d [flags] video"},
		{"--version", "ff4d dev\n"},
	} {
		if got, err := runFF4D(t, strings.Fields(test.args)...); err != nil || !strings.Contains(got, test.want) {
			t.Errorf("ff4d %s: got %q and error %v, want %q", test.args, got, err, test.want)
		}
	}
	for args, want := range map[string]string{
		"--sise 10 clip.mp4":           "Run ff4d -h",
		"--no-config missing-clip.mp4": "missing-clip.mp4",
	} {
		if _, err := runFF4D(t, strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ff4d %s: got error %v, want %q in it", args, err, want)
		}
	}
}

func TestRunWithAVideo(t *testing.T) {
	source := makeVideo(t)
	output := filepath.Join(t.TempDir(), "small.mp4")
	args := []string{"--no-config", "-s", "0.2", "-a", "48", "--from", "1", "--to", "2", "-o", output}

	commands, err := runFF4D(t, append(args, "--dry-run", source)...)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(commands), "\n"); len(lines) != 2 ||
		!strings.HasPrefix(lines[0], "ffmpeg ") || !strings.HasPrefix(lines[1], "ffmpeg ") {
		t.Errorf("--dry-run should print two ffmpeg commands and nothing else, but got:\n%s", commands)
	}
	if _, err := os.Stat(output); err == nil {
		t.Error("--dry-run made a video")
	}

	saved, err := runFF4D(t, append(args, source)...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(saved) != output {
		t.Errorf("stdout should only have the video's path, but got:\n%s", saved)
	}
	if info, err := os.Stat(output); err != nil || info.Size() == 0 || float64(info.Size()) > 0.2*bytesPerMiB {
		t.Errorf("want a video under 0.2 MiB, got %v with error %v", info, err)
	}

	if _, err := runFF4D(t, "--no-config", "-s", "nan", "-x", "0x0x0x0", source); err == nil || len(splitErrors(err)) != 2 {
		t.Errorf("got error %v, want one for the size and one for the crop", err)
	}
}
