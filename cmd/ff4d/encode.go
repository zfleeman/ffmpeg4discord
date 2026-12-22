package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// minRetryStep is the smallest cut to the target on each retry. An output that lands just over the target would
// otherwise try again at almost the same bitrate.
const minRetryStep = 0.02

// result is a finished encode.
type result struct {
	path     string
	sizeMiB  float64
	commands []string // the ffmpeg commands, for showing to the user
}

// progress says how far along an encode is. The web page uses it for its progress bar.
type progress struct {
	attempt int
	pass    string        // "first", "second", or "single"
	started time.Time     // when this pass started
	done    time.Duration // how much of the clip this pass has encoded, or 0 if ffmpeg hasn't said yet
}

// encode runs the plan, and runs it again at a lower bitrate until the output is under the target size. With approx,
// it keeps the first try. Canceling ctx stops ffmpeg. onProgress can be nil.
func encode(ctx context.Context, p *plan, approx bool, onProgress func(progress)) (_ *result, err error) {
	// Every attempt shares one stats folder. A retry only lowers the bitrate, so it can reuse the first pass's stats.
	folder, err := os.MkdirTemp("", "ff4d-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(folder)

	// Don't leave half a video behind, but never delete a file that was there before
	if _, statErr := os.Stat(p.output); os.IsNotExist(statErr) {
		defer func() {
			if err != nil {
				os.Remove(p.output)
			}
		}()
	}

	goal := p.settings.targetMiB
	target := goal
	for attempt := 1; ; attempt++ {
		passes, err := p.passes(target, folder)
		if err != nil {
			return nil, fmt.Errorf("ff4d couldn't get this clip under %.2f MiB: %w", goal, err)
		}
		if attempt > 1 && len(passes) == 2 {
			passes = passes[1:]
		}
		for _, pass := range passes {
			status("%s", passTitle(pass.name))
			now := progress{attempt: attempt, pass: pass.name, started: time.Now()}
			report := func(done time.Duration) {
				if onProgress != nil {
					now.done = done
					onProgress(now)
				}
			}
			report(0)
			if err := runFFmpeg(ctx, pass.args, p.settings.verbose, report); err != nil {
				return nil, p.explainFailure(ctx, err, pass.name, target)
			}
		}

		info, err := os.Stat(p.output)
		if err != nil {
			return nil, err
		}
		size := float64(info.Size()) / bytesPerMiB
		if size < goal || approx {
			commands, err := p.displayCommands(target)
			return &result{path: p.output, sizeMiB: size, commands: commands}, err
		}
		status("%s The output is %.2f MiB, which is over the target of %g MiB. Trying again at a lower bitrate.",
			colored(yellow, "Too big:"), size, goal)
		target *= min(goal/size, 1-minRetryStep)
	}
}

func passTitle(name string) string {
	switch name {
	case "first":
		return "First pass: studying the video"
	case "second":
		return "Second pass: writing the video"
	default:
		return "Encoding in one pass (hardware encoder)"
	}
}

// displayCommands returns the commands for a target size, ready to paste into a terminal.
func (p *plan) displayCommands(targetMiB float64) ([]string, error) {
	passes, err := p.passes(targetMiB, "")
	if err != nil {
		return nil, err
	}
	commands := make([]string, len(passes))
	for i, pass := range passes {
		commands[i] = "ffmpeg " + joinForDisplay(pass.args)
	}
	return commands, nil
}

// ffmpegError is a failed ffmpeg run. ffmpeg has already printed the reason to the terminal.
type ffmpegError struct {
	pass    string
	command string
	hint    string // a suggestion for this codec, or ""
	err     error
}

func (e *ffmpegError) Error() string {
	text := fmt.Sprintf("ffmpeg failed during the %s pass (%v). Its own error message is above.\n\nThe command was:\n  %s",
		e.pass, e.err, e.command)
	if e.hint != "" {
		text += "\n\n" + e.hint
	}
	return text
}

func (e *ffmpegError) Unwrap() error { return e.err }

// explainFailure adds the command and a suggestion to an error from runFFmpeg.
func (p *plan) explainFailure(ctx context.Context, err error, passName string, targetMiB float64) error {
	if ctx.Err() != nil {
		return ctx.Err() // the user stopped it, so nothing is wrong
	}
	if _, missing := errors.AsType[missingProgram](err); missing {
		return err
	}
	failure := &ffmpegError{pass: passName, err: err}
	if commands, err := p.displayCommands(targetMiB); err == nil {
		failure.command = commands[len(commands)-1]
		if passName == "first" {
			failure.command = commands[0]
		}
	}
	if p.codec.hardware() {
		failure.hint = p.codec.name + " needs a matching GPU and driver. If this computer doesn't have one, try a software codec like x264 (-c x264)."
	}
	if p.codec.gpu == vaapi {
		failure.hint += " The vainfo command lists the codecs your driver can encode."
	}
	return failure
}
