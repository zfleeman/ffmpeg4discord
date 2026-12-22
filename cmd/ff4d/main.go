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
	"github.com/zfleeman/ffmpeg4discord/internal/twopass"
	"github.com/zfleeman/ffmpeg4discord/internal/version"
	"github.com/zfleeman/ffmpeg4discord/internal/web"
)

type appDeps struct {
	stdout      io.Writer
	stderr      io.Writer
	parseArgs   func(argv []string) (cli.Args, error)
	checkUpdate func(ctx context.Context) version.Info
	newTwoPass  func(ctx context.Context, filename string) (*twopass.TwoPass, error)
	runLoop     web.LoopFunc
	serveWeb    func(ctx context.Context, srv *web.Server, port int) error
}

func defaultDeps() appDeps {
	return appDeps{
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		parseArgs:   cli.Parse,
		checkUpdate: version.Check,
		newTwoPass:  twopass.New,
		runLoop:     twopass.RunLoop,
		serveWeb: func(ctx context.Context, srv *web.Server, port int) error {
			return srv.ListenAndServe(ctx, port, web.OpenBrowser)
		},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(run(ctx, os.Args[1:], defaultDeps()))
}

func run(ctx context.Context, argv []string, deps appDeps) int {
	logger := log.New(deps.stderr, "", 0)

	args, err := deps.parseArgs(argv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		logger.Print(err)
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
		fmt.Fprintf(
			deps.stdout,
			"\033[33mUpdate available: v%s (you are running v%s).\nDownload the latest release: %s\033[0m\n",
			ver.Latest, ver.Current, ver.ReleaseURL,
		)
	}

	if args.Web && args.DryRun {
		logger.Print("--dry-run is ignored with --web. Pick your settings in the browser instead.")
	}

	absInput, err := filepath.Abs(args.Filename)
	if err != nil {
		logger.Printf("invalid input path %q: %v", args.Filename, err)
		return 1
	}

	settings := settingsFromArgs(args)

	tp, err := deps.newTwoPass(ctx, absInput)
	if err != nil {
		logger.Print(err)
		return 1
	}

	if args.Web {
		// Validate initial --from / --to flags before launching the local server.
		if _, _, err := tp.ClipTimes(settings); err != nil {
			logger.Print(err)
			return 1
		}
		srv := web.NewServer(tp, settings, args.Approx, ver, web.ServerOptions{
			RunLoop: deps.runLoop,
			Logger:  logger,
			Context: ctx,
		})
		if err := deps.serveWeb(ctx, srv, args.Port); err != nil && !errors.Is(err, context.Canceled) {
			logger.Print(err)
			return 1
		}
		return 0
	}

	var result twopass.EncodeResult
	if args.DryRun {
		result, err = tp.Run(ctx, settings, twopass.RunOptions{DryRun: true})
	} else {
		result, err = deps.runLoop(ctx, tp, settings, args.Approx, nil)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Print("Cancelled.")
			return 130
		}
		logger.Print(err)
		return 1
	}

	if args.DryRun {
		fmt.Fprintln(deps.stdout, twopass.FormatCommands(result.Commands))
		if !args.Approx {
			fmt.Fprintln(deps.stdout, "\nIf the output lands over the target size, ff4d re-encodes it at a lower bitrate.")
		}
		return 0
	}

	fmt.Fprintf(deps.stdout, "\n%s\n\n%s\n", twopass.FormatCommands(result.Commands), web.SuccessMessage(result))
	return 0
}

func settingsFromArgs(args cli.Args) twopass.EncodeSettings {
	return twopass.EncodeSettings{
		TargetFilesize:  args.TargetFilesize,
		Output:          args.Output,
		Start:           args.Start,
		End:             args.End,
		FilenameTimes:   args.FilenameTimes,
		AudioBitrate:    args.AudioBitrate,
		Codec:           args.Codec,
		Crop:            args.Crop,
		Resolution:      args.Resolution,
		Framerate:       args.Framerate,
		NoAudio:         args.NoAudio,
		Amix:            args.Amix,
		AmixNormalize:   args.AmixNormalize,
		AudioStreams:    args.AudioStreams,
		AudioStreamsSet: args.AudioStreamsSet,
		Verbose:         args.Verbose,
	}
}
