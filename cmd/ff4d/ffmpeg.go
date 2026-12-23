package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// This is the only file that starts ffmpeg or ffprobe. exec.Command passes each argument straight to the program
// without a shell, so spaces and quotes in a file name can't break a command.

// runFFprobe returns what ffprobe knows about a video, as JSON.
func runFFprobe(path string) ([]byte, error) {
	cmd := exec.Command("ffprobe", "-v", "error",
		"-show_format", "-show_streams", "-show_program_version", "-of", "json", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, missingProgram{"ffprobe"}
	}
	if err != nil {
		// ffprobe's last line names the file and the problem, e.g. "clip.mp4: No such file or directory"
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if reason := strings.TrimSpace(lines[len(lines)-1]); reason != "" {
			return nil, errors.New(reason)
		}
		return nil, fmt.Errorf("ffprobe couldn't read %s: %w", path, err)
	}
	return output, nil
}

// runFFmpeg runs one pass and waits for it to finish. ffmpeg prints its own status line and errors to the terminal.
// onProgress is called about twice a second with how much of the clip is encoded. Canceling ctx stops ffmpeg.
func runFFmpeg(ctx context.Context, args []string, verbose bool, onProgress func(time.Duration)) error {
	logLevel := "error"
	if verbose {
		logLevel = "verbose"
	}
	extra := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", logLevel, "-stats", "-progress", "pipe:1"}
	cmd := exec.CommandContext(ctx, "ffmpeg", append(extra, args...)...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return missingProgram{"ffmpeg"}
		}
		return err
	}
	lines := bufio.NewScanner(stdout) // ends when ffmpeg exits
	for lines.Scan() {
		if done, ok := parseProgress(lines.Text()); ok {
			onProgress(done)
		}
	}
	return cmd.Wait()
}

// parseProgress reads one line of ffmpeg's -progress output. Only lines like "out_time_us=1500000" matter.
func parseProgress(line string) (time.Duration, bool) {
	name, value, _ := strings.Cut(line, "=")
	// Older versions call it out_time_ms, but it's in microseconds there too
	if name != "out_time_us" && name != "out_time_ms" {
		return 0, false
	}
	microseconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || microseconds <= 0 { // "N/A" until the first frame is done
		return 0, false
	}
	return time.Duration(microseconds) * time.Microsecond, true
}

// missingProgram is the error for ffmpeg or ffprobe not being installed. It says how to get it.
type missingProgram struct{ name string }

func (e missingProgram) Error() string {
	how := "Install ffmpeg with your package manager, e.g. sudo apt install ffmpeg"
	switch runtime.GOOS {
	case "windows":
		how = "Install ffmpeg with this command, then open a new terminal:\n  winget install Gyan.FFmpeg"
	case "darwin":
		how = "Install ffmpeg with this command:\n  brew install ffmpeg"
	}
	return fmt.Sprintf("%s isn't installed, and ff4d needs it. %s", e.name, how)
}
