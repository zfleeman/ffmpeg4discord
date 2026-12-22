package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/zfleeman/ffmpeg4discord/internal/cli"
	"github.com/zfleeman/ffmpeg4discord/internal/encode"
	"github.com/zfleeman/ffmpeg4discord/internal/version"
	"github.com/zfleeman/ffmpeg4discord/internal/web"
)

const (
	ansiRed    = "\033[31m"
	ansiYellow = "\033[33m"
	ansiReset  = "\033[0m"
)

type appDeps struct {
	stdout      io.Writer
	stderr      io.Writer
	parseArgs   func(argv []string) (cli.Args, error)
	checkUpdate func(ctx context.Context) version.Info
	newEncoder  func(ctx context.Context, filename string) (*encode.Encoder, error)
	runLoop     web.LoopFunc
	serveWeb    func(ctx context.Context, srv *web.Server, port int) error
}

func defaultDeps() appDeps {
	return appDeps{
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		parseArgs:   cli.Parse,
		checkUpdate: version.Check,
		newEncoder:  encode.New,
		runLoop:     encode.RunLoop,
		serveWeb: func(ctx context.Context, srv *web.Server, port int) error {
			return srv.ListenAndServe(ctx, port, web.OpenBrowser)
		},
	}
}

func main() {
	// Keep CLI warnings clean without date/time prefixes.
	log.SetFlags(0)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(run(ctx, os.Args[1:], defaultDeps()))
}

func run(ctx context.Context, argv []string, deps appDeps) int {
	args, err := deps.parseArgs(argv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		printError(deps.stderr, err.Error())
		return 1
	}

	// Check GitHub Releases with a short timeout; failures never block startup.
	ver := deps.checkUpdate(ctx)
	if ver.Current != "" {
		fmt.Fprintf(deps.stdout, "ffmpeg4discord v%s\n", ver.Current)
	} else {
		fmt.Fprintln(deps.stdout, "ffmpeg4discord")
	}
	if ver.UpdateAvailable() {
		notice := fmt.Sprintf(
			"Update available: v%s (you are running v%s).\nDownload the latest release: %s",
			ver.Latest, ver.Current, ver.ReleaseURL,
		)
		fmt.Fprintln(deps.stdout, colorize(deps.stdout, ansiYellow, notice))
	}

	if args.Web && args.DryRun {
		fmt.Fprintln(deps.stderr, "--dry-run is ignored with --web. Pick your settings in the browser instead.")
	}

	absInput, err := filepath.Abs(args.Filename)
	if err != nil {
		printError(deps.stderr, fmt.Sprintf("invalid input path %q: %v", args.Filename, err))
		return 1
	}

	enc, err := deps.newEncoder(ctx, absInput)
	if err != nil {
		printError(deps.stderr, err.Error())
		return 1
	}

	if args.Web {
		// Validate initial --from / --to flags before launching the local server.
		if _, _, err := enc.ClipTimes(args.Settings); err != nil {
			printError(deps.stderr, err.Error())
			return 1
		}
		srv := web.NewServer(enc, args.Settings, args.Approx, ver, web.ServerOptions{
			RunLoop: deps.runLoop,
			Context: ctx,
		})
		if err := deps.serveWeb(ctx, srv, args.Port); err != nil && !errors.Is(err, context.Canceled) {
			printError(deps.stderr, err.Error())
			return 1
		}
		return 0
	}

	var result encode.Result
	if args.DryRun {
		result, err = enc.Run(ctx, args.Settings, encode.RunOptions{DryRun: true})
	} else {
		result, err = deps.runLoop(ctx, enc, args.Settings, args.Approx, nil)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(deps.stderr, "Cancelled.")
			return 130
		}
		printError(deps.stderr, err.Error())
		return 1
	}

	if args.DryRun {
		fmt.Fprintln(deps.stdout, encode.FormatCommands(result.Commands))
		if !args.Approx {
			fmt.Fprintln(deps.stdout, "\nIf the output lands over the target size, ff4d re-encodes it at a lower bitrate.")
		}
		return 0
	}

	fmt.Fprintf(deps.stdout, "\n%s\n\n%s\n", encode.FormatCommands(result.Commands), encode.SuccessMessage(result))
	return 0
}

func printError(w io.Writer, msg string) {
	fmt.Fprintln(w, colorize(w, ansiRed, msg))
}

// colorize wraps text in ANSI codes only when w is an interactive terminal.
func colorize(w io.Writer, code, text string) string {
	f, ok := w.(*os.File)
	if !ok {
		return text
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return text
	}
	return code + text + ansiReset
}
