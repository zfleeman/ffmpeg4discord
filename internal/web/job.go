package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/zfleeman/ffmpeg4discord/internal/twopass"
)

var (
	passLabels = map[string]string{
		"first":  "First pass",
		"second": "Second pass",
		"single": "Encoding",
	}
	progressTimeRe = regexp.MustCompile(`(?m)^out_time_(?:us|ms)=(\d+)\r?$`)
)

// StatusPayload is the JSON returned by GET /status.
type StatusPayload struct {
	State   string   `json:"state"`
	Percent *float64 `json:"percent,omitempty"`
	Label   string   `json:"label,omitempty"`
}

// ProgressSeconds reads the newest encoded timestamp (in seconds) from an FFmpeg -progress file.
// Returns (0, false) if the file doesn't exist yet or only contains "N/A".
func ProgressSeconds(progressFile string) (float64, bool) {
	if progressFile == "" {
		return 0, false
	}
	data, err := os.ReadFile(progressFile)
	if err != nil {
		return 0, false
	}
	matches := progressTimeRe.FindAllSubmatch(data, -1)
	if len(matches) == 0 {
		return 0, false
	}
	var us int64
	for _, b := range matches[len(matches)-1][1] {
		us = us*10 + int64(b-'0')
	}
	return float64(us) / 1_000_000, true
}

// LoopFunc runs the retry encode loop; tests can replace it to avoid invoking FFmpeg.
type LoopFunc func(
	ctx context.Context,
	tp *twopass.TwoPass,
	settings twopass.EncodeSettings,
	approx bool,
	onPass twopass.PassCallback,
) (twopass.EncodeResult, error)

// EncodeJob tracks a background Web UI encode while the browser polls /status.
type EncodeJob struct {
	mu           sync.Mutex
	values       FormValues
	clipSeconds  float64
	codec        string
	state        string // "running", "done", or "failed"
	attempt      int
	passName     string
	progressFile string
	passStarted  time.Time
	result       twopass.EncodeResult
	errors       []string
	now          func() time.Time
	logger       *log.Logger
}

// NewEncodeJob creates a running job for the submitted form values.
func NewEncodeJob(values FormValues, clipSeconds float64, codec string, now func() time.Time, logger *log.Logger) *EncodeJob {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = log.Default()
	}
	return &EncodeJob{
		values:      values,
		clipSeconds: clipSeconds,
		codec:       codec,
		state:       "running",
		now:         now,
		logger:      logger,
	}
}

// StartPass updates progress metadata right before FFmpeg starts each pass.
func (j *EncodeJob) StartPass(passName, progressFile string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	// A retry that reuses pass 1's stats starts straight on "second" right after the last "second".
	if passName != "second" || j.passName == "second" {
		j.attempt++
	}
	j.progressFile = progressFile
	j.passStarted = j.now()
	j.passName = passName
}

// Run executes the encode loop and records the final result or user-facing error.
func (j *EncodeJob) Run(ctx context.Context, runLoop LoopFunc, tp *twopass.TwoPass, settings twopass.EncodeSettings, approx bool) {
	res, err := runLoop(ctx, tp, settings, approx, j.StartPass)

	j.mu.Lock()
	defer j.mu.Unlock()

	if err == nil {
		j.result = res
		j.state = "done"
		return
	}

	var settingErr *twopass.SettingError
	var ffErr *twopass.FFmpegError
	switch {
	case errors.As(err, &settingErr):
		j.errors = []string{settingErr.Error()}
	case errors.As(err, &ffErr):
		j.logger.Print(ffErr.Error())
		j.errors = []string{"FFmpeg failed while encoding. Its error message is in the terminal running ff4d."}
	default:
		j.logger.Printf("The encode failed: %v", err)
		j.errors = []string{"Something went wrong while encoding. The details are in the terminal running ff4d."}
	}
	j.state = "failed"
}

// Snapshot returns a thread-safe copy of the job state for rendering the index page.
func (j *EncodeJob) Snapshot() (state string, values FormValues, res twopass.EncodeResult, errs []string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state, j.values, j.result, append([]string(nil), j.errors...)
}

// IsRunning reports whether the job is currently encoding.
func (j *EncodeJob) IsRunning() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state == "running"
}

// Status builds the JSON payload served at GET /status.
func (j *EncodeJob) Status() StatusPayload {
	j.mu.Lock()
	state := j.state
	passName := j.passName
	progressFile := j.progressFile
	passStarted := j.passStarted
	attempt := j.attempt
	clipSeconds := j.clipSeconds
	codec := j.codec
	nowFn := j.now
	j.mu.Unlock()

	if state != "running" {
		return StatusPayload{State: state}
	}
	if passName == "" {
		zero := 0.0
		return StatusPayload{State: "running", Percent: &zero, Label: "Starting…"}
	}

	var start, share float64
	switch passName {
	case "first":
		start, share = 0, 50
	case "second":
		start, share = 50, 50
	default:
		start, share = 0, 100
	}

	seconds, ok := ProgressSeconds(progressFile)
	var done float64
	var label string
	if !ok {
		elapsed := nowFn().Sub(passStarted).Seconds()
		if elapsed < 0 {
			elapsed = 0
		}
		label = fmt.Sprintf("%s: running for %.0f s", passLabels[passName], elapsed)
		// VP9 and AV1 first passes write no video frames, so FFmpeg never reports out_time_us.
		if (codec == "vp9" || codec == "av1") && passName == "first" {
			label += fmt.Sprintf(". %s doesn't report progress until this pass ends.", strings.ToUpper(codec))
		}
	} else {
		done = math.Min(seconds/clipSeconds, 1)
		label = fmt.Sprintf("%s: %.0f%%", passLabels[passName], done*100)
	}

	if attempt > 1 {
		label = fmt.Sprintf("Attempt %d, since the last one was over the target. %s", attempt, label)
	}

	pct := math.Round((start+share*done)*10) / 10
	return StatusPayload{State: "running", Percent: &pct, Label: label}
}
