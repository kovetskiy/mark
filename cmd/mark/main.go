package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	mark "github.com/kovetskiy/mark/v17"
	"github.com/kovetskiy/mark/v17/util"
	"github.com/rs/zerolog/log"
)

var (
	version = "dev"
	commit  = "none"
)

func main() {
	// Ctrl-C or a SIGTERM cancels ctx rather than killing the process where it
	// stands. Every Confluence request carries ctx, so a read in flight, or
	// the backoff before retrying any request, is cut short -- a write already
	// sent is given a short grace to answer first -- and the current file
	// stops there; the run then saves its page manifest, writes its report and
	// shuts down. Killed outright, it would never close the headless Chrome
	// drawing its diagrams, which would be left running along with
	// its temporary profile directory.
	//
	// Nothing else cancels ctx, so it is done only once a signal has arrived.
	// The first signal is all it needs, and while NotifyContext stays
	// registered every later one is swallowed too. Letting go of them as soon
	// as the first arrives puts the default back, so a second Ctrl-C still ends
	// a run that is taking too long to wind down -- a diagram still being
	// drawn, or a manifest save to a server that has stopped answering -- at
	// the price of the cleanup and the manifest the first one was waiting for.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
		log.Warn().Msgf("%s: cancelling the current file and stopping; send it again to stop at once, skipping the cleanup", context.Cause(ctx))
	}()

	if err := util.Run(ctx, buildVersion(version, commit, readBuildInfo()), os.Args); err != nil {
		log.Fatal().Msg(runError(ctx, err).Error())
	}
}

// runError is what to say of a run that ended in err. "context canceled" says
// nothing about who cancelled it, so a run the signal ended names the signal.
// Only then: a file's own cancellation is that file's failure, and the files
// that failed say more than a signal that came after. The warnings that failed
// the run are said beside the signal.
func runError(ctx context.Context, err error) error {
	cause := context.Cause(ctx)
	if cause == nil || !errors.Is(err, context.Canceled) {
		return err
	}

	var filesFailed *mark.FilesFailedError
	if errors.As(err, &filesFailed) {
		return err
	}

	var warningsFailed *mark.WarningsError
	if errors.As(err, &warningsFailed) {
		return errors.Join(cause, warningsFailed)
	}

	return cause
}
