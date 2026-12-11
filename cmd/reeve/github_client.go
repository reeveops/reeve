package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/config/schemas"
	gh "github.com/reeveops/reeve/internal/vcs/github"
)

// newGitHubClient applies the comment flags, then builds the GitHub client
// for repoFull (owner/name) with the comment author options.
func newGitHubClient(ctx context.Context, cmd *cobra.Command, token, repoFull string, shared *schemas.Shared) (*gh.Client, error) {
	if err := applyCommentFlags(cmd, shared); err != nil {
		return nil, err
	}
	parts := strings.SplitN(repoFull, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("invalid --repo %q: want owner/name", repoFull)
	}
	return gh.New(ctx, token, parts[0], parts[1], commentAuthorOptions(cmd, shared)...)
}

// commentAuthorOptions passes the comment author to the client. The two
// sources stay separate because they are trusted differently:
// --comment-author comes from the workflow and is used as-is, while
// comments.author comes from config the PR head can edit, so the client
// checks the PR's changed files before using it.
func commentAuthorOptions(cmd *cobra.Command, shared *schemas.Shared) []gh.Option {
	var opts []gh.Option
	if f := cmd.Flags().Lookup("comment-author"); f != nil && f.Changed {
		opts = append(opts, gh.WithCommentAuthor(f.Value.String()))
	}
	if shared != nil && strings.TrimSpace(shared.Comments.Author) != "" {
		opts = append(opts, gh.WithConfigCommentAuthor(shared.Comments.Author))
	}
	return opts
}
