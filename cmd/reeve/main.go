package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	// Register the default IaC engine set (pulumi). A build wanting a
	// subset imports individual engine packages instead.
	_ "github.com/reeveops/reeve/internal/iac/all"
	// Register the default notification channel set (slack, webhook,
	// pagerduty, github_issue, otel_annotation). A build wanting a subset
	// imports individual channel packages instead.
	_ "github.com/reeveops/reeve/internal/notify/all"

	"github.com/reeveops/reeve/internal/run"
)

func main() {
	// SIGINT/SIGTERM cancel the root context so a cancelled CI job (GitHub
	// Actions sends SIGTERM, then SIGKILL ~7.5s later) stops engine
	// subprocesses gracefully and releases the locks the run holds instead
	// of leaving holders pinned for the full lease ttl. Subcommands pick
	// this up via cmd.Context().
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := NewRootCmd().ExecuteContext(ctx); err != nil {
		printError(os.Stderr, err)
		os.Exit(1)
	}
}

// printError writes the command's final error to the CI log in cobra's
// "Error: ..." shape (the action's unlock arm matches on it), through the
// credential-rule floor: an error can quote a token or a credential from
// config. Config adds no redaction rules (BuildRedactor ignores it), so this
// is the same rule set the reporter's log line uses. The run's invocation
// redactor is released before this line; a run error that can carry a
// resolved credential value is redacted with it before it is returned.
func printError(w io.Writer, err error) {
	fmt.Fprintln(w, "Error:", run.BuildRedactor(nil).Redact(err.Error()))
}
