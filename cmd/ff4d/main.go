// Command ff4d compresses a video to fit under a file size, using ffmpeg.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, colored(red, "Error:"), err)
		os.Exit(1)
	}
}

func run(args []string) error {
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
	return errors.New("only --dry-run works so far")
}

// printCommands shows what the encode looks like as plain ffmpeg commands. Only the commands go to stdout, so
// `ff4d --dry-run clip.mp4 > commands.sh` saves just those.
func printCommands(p *plan) error {
	passes, err := p.passes(p.settings.TargetMiB, "")
	if err != nil {
		return err
	}
	for _, pass := range passes {
		fmt.Println("ffmpeg " + joinForDisplay(pass.args))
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
