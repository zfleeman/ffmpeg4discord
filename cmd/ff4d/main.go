// Command ff4d compresses a video to fit under a file size, using ffmpeg.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
)

func main() {
	// Ctrl+C, or closing the window on Windows, cancels ctx. That stops ffmpeg and lets ff4d clean up before it exits.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := run(ctx, os.Args[1:])
	switch {
	case errors.Is(err, context.Canceled):
		status("\nStopped.")
		os.Exit(130) // what shells use for Ctrl+C
	case err != nil:
		status("%s %v", colored(red, "Error:"), err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		printHelp(os.Stdout)
		return nil
	}
	o, err := parseFlags(args, defaultConfigPath())
	if errors.Is(err, flag.ErrHelp) {
		printHelp(os.Stdout)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w\n\nRun ff4d -h to see every flag", err)
	}
	if o.Version {
		fmt.Println("ff4d", currentVersion())
		return nil
	}

	update := checkForUpdate(latestReleaseURL, currentVersion())
	defer func() {
		select {
		case latest := <-update:
			status("\nff4d %s is out (you have %s): https://github.com/zfleeman/ffmpeg4discord/releases/latest",
				latest, currentVersion())
		default: // no answer yet, or nothing new
		}
	}()

	if o.Config != "" {
		status("Using the settings in %s", o.Config)
	}
	video, err := readVideo(o.Video)
	if err != nil {
		return err
	}
	if o.Web {
		if o.DryRun {
			status("%s --dry-run does nothing with --web.", colored(yellow, "Warning:"))
		}
		ui, err := newWebUI(ctx, video, o, update)
		if err != nil {
			return err
		}
		return serveWeb(ctx, ui, o.Port, openInBrowser)
	}

	p, err := newPlan(video, o.Settings)
	if err != nil {
		return err
	}
	for _, warning := range p.warnings {
		status("%s %s", colored(yellow, "Warning:"), warning)
	}
	if o.DryRun {
		return printCommands(p)
	}

	done, err := encode(ctx, p, o.Approx, nil)
	if err != nil {
		return err
	}
	status("\n%s\n\n%s\n", commandsTitle(len(done.commands)), strings.Join(done.commands, "\n\n"))
	status("Saved a %.2f MiB video to:", done.sizeMiB)
	fmt.Println(done.path)
	return nil
}

// commandsTitle introduces the ffmpeg commands that an encode ran.
func commandsTitle(count int) string {
	if count == 1 {
		return "Here's what this encode looks like as a plain ffmpeg command:"
	}
	return "Here's what this encode looks like as plain ffmpeg commands (two-pass encoding runs ffmpeg twice):"
}

// printCommands shows what the encode looks like as plain ffmpeg commands. Only the commands go to stdout, so
// `ff4d --dry-run clip.mp4 > commands.sh` saves just those.
func printCommands(p *plan) error {
	commands, err := p.displayCommands(p.settings.TargetMiB)
	if err != nil {
		return err
	}
	for _, command := range commands {
		fmt.Println(command)
	}
	return nil
}

// status prints a line for the user on stderr, which keeps stdout for output that other programs might read.
func status(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// Terminal color codes
const (
	red    = "\033[31m"
	yellow = "\033[33m"
	reset  = "\033[0m"
)

// colored adds a color when stderr is a terminal that supports it, and not a file or another program.
func colored(color, text string) string {
	info, err := os.Stderr.Stat()
	isTerminal := err == nil && info.Mode()&os.ModeCharDevice != 0
	oldWindowsConsole := runtime.GOOS == "windows" && os.Getenv("WT_SESSION") == ""
	if !isTerminal || oldWindowsConsole || os.Getenv("NO_COLOR") != "" {
		return text
	}
	return color + text + reset
}
