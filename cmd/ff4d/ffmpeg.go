package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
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
