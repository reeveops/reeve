// Package vcs defines the version-control system abstraction. Adapters
// (internal/vcs/github, future: gitlab) satisfy small use-site interfaces
// declared by their consumers. This file holds shared types referenced
// across adapters and core.
package vcs

import "errors"

// PR is the minimum normalized PR shape consumed across reeve.
type PR struct {
	Number  int
	HeadSHA string
	BaseRef string
	// BaseSHA is the base branch's commit at the moment the PR metadata was
	// fetched. It comes from the same response as HeadSHA and IsFork, so the
	// three describe one snapshot. Trusted configuration is read at this
	// commit. A consumer must never replace it with BaseRef resolved later:
	// a branch name moves, a commit SHA does not.
	BaseSHA string
	// BaseRepo is the target repository ("owner/name"). Trusted files are
	// read from it, also for a fork PR.
	BaseRepo string
	// HeadRepo is the repository the head commit lives in ("owner/name").
	// It differs from BaseRepo for a fork PR. It is empty when GitHub
	// omits the head repository, for example after a fork is deleted, so
	// callers must not assume it is set.
	HeadRepo string
	Title    string
	Author   string
	// IsFork reports that the head commit is not known to live in BaseRepo.
	// It is true when HeadRepo is empty, which is the fail-closed choice.
	IsFork  bool
	IsDraft bool
	// RepoPrivate reports whether the base repository is private. It gates
	// the approvals safety default: on a public repo any GitHub user can
	// submit an approving review, so unlisted reviews are not counted
	// unless explicitly opted in. Defaults false (public) when an adapter
	// cannot determine visibility, which is the fail-closed (stricter)
	// choice.
	RepoPrivate bool
	OpenedAt    string // RFC3339
	URL         string
}

// CommentCapabilities describes optional VCS features. Capability detection
// avoids hard-coding per-platform behavior in core.
type CommentCapabilities struct {
	SupportsEdit bool // GitHub + GitLab = true; false triggers append fallback
}

// CommentApprovalConfig configures the opt-in pr_comment approval source. The
// adapter reads historical PR comments directly (not the dispatched event), so
// it MUST re-enforce the same author_association authorization gate that
// action.yml applies to `/reeve ...` commands - a comment from an unauthorized
// commenter is not vouched for by anything upstream. All fields are populated
// from the same action inputs that gate command dispatch.
type CommentApprovalConfig struct {
	// Command is the full trigger phrase, e.g. "/reeve approve". Its first
	// token is accepted as a command prefix in addition to CommandPrefixes;
	// its remaining tokens form the verb that must follow the prefix.
	Command string
	// CommandPrefixes is the set of accepted comment prefixes (default
	// "/reeve"), mirroring the action's command-prefix input.
	CommandPrefixes []string
	// AllowedAssociations is the author_association allowlist (e.g. OWNER,
	// MEMBER, COLLABORATOR). Values are compared case-insensitively. A comment
	// whose author_association is not listed never counts as an approval.
	AllowedAssociations []string
}

// ChecksGreenOpts controls which check_runs ChecksGreen treats as "self" and
// therefore skips when computing the green/red verdict. The defaults (zero
// value) skip nothing - callers must populate this from their CI environment.
//
// Two skip mechanisms exist because each handles a different failure mode:
//
//   - IgnoreRunID skips check_runs created by the *current* CI run (e.g.
//     GitHub Actions GITHUB_RUN_ID). Adapters may also derive the current
//     check name from that run and skip prior runs with the same name.
//   - IgnoreNames skips check_runs whose name appears in this list,
//     regardless of which run produced them. Required because a previous
//     failed reeve apply leaves a `conclusion=failure` check_run on the same
//     SHA; without a name-based skip every subsequent apply on that SHA
//     would fail the gate forever. Match is exact and case-sensitive.
type ChecksGreenOpts struct {
	IgnoreRunID int64
	IgnoreNames []string
	// AllowZeroChecks treats a commit with no evidence at all - zero check
	// runs and zero statuses - as passing. Repos where reeve is the only
	// check opt in via preconditions.allow_zero_checks; the default is a
	// denial: nothing observed is not passing evidence.
	AllowZeroChecks bool
}

// RevisionFile is one file read at an exact commit.
type RevisionFile struct {
	// Path is repository-relative with forward slashes.
	Path string
	Data []byte
}

// MaxRevisionFileBytes caps one file read at an exact revision. Config and
// CODEOWNERS files are small. A larger file is refused, not truncated.
const MaxRevisionFileBytes = 1 << 20

// Exact-revision reads fail closed. Each refusal has its own error so a
// caller, and a test, can tell them apart with errors.Is.
var (
	// ErrNotExactRevision: the revision is not a full commit SHA. A branch
	// name or a short SHA can move or be ambiguous.
	ErrNotExactRevision = errors.New("revision is not a full commit SHA")
	// ErrWrongRepository: the read named a repository other than the one
	// the client is bound to. A fork PR must not route a trusted read to
	// the fork.
	ErrWrongRepository = errors.New("read is not for the target repository")
	// ErrRevisionMismatch: the server answered for a different commit, or
	// the file content does not match the object the commit's tree names.
	ErrRevisionMismatch = errors.New("content does not match the requested revision")
	// ErrPathNotAllowed: the path is outside what the capability can read.
	ErrPathNotAllowed = errors.New("path is not allowed for this read")
	// ErrNotRegularFile: the path is a symlink, a submodule, or a
	// directory. It is never followed.
	ErrNotRegularFile = errors.New("path is not a regular file")
	// ErrRevisionFileTooLarge: the file exceeds MaxRevisionFileBytes.
	ErrRevisionFileTooLarge = errors.New("file is too large")
	// ErrRevisionNotFound: the server has no commit with that SHA in the
	// target repository. Nothing was read, so this says nothing about any
	// path. It is never ErrRevisionFileNotFound.
	ErrRevisionNotFound = errors.New("revision not found in the target repository")
	// ErrRevisionFileNotFound: the commit was read and the path does not
	// exist in it.
	ErrRevisionFileNotFound = errors.New("file not found at the revision")
	// ErrIncompleteListing: the server truncated a directory listing, so
	// the set of files is not known.
	ErrIncompleteListing = errors.New("directory listing is incomplete")
)
