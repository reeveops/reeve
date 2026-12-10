package main

import (
	"errors"
	"testing"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/config"
	"github.com/reeveops/reeve/internal/config/schemas"
)

func approvalFlagCmd(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "x", RunE: func(*cobra.Command, []string) error { return nil }}
	addApprovalFlags(cmd)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestApprovalBindingFlag(t *testing.T) {
	t.Parallel()
	yes := true
	tests := []struct {
		name    string
		args    []string
		config  string
		old     *bool
		want    string
		wantErr error
	}{
		{name: "unset flag leaves config alone", config: "sha", want: "sha"},
		{name: "flag overrides config", args: []string{"--approval-binding", "strict_sha"}, config: "sha", want: "strict_sha"},
		{name: "flag replaces the retired key", args: []string{"--approval-binding", "sha"}, old: &yes, want: "sha"},
		{name: "unknown value is refused", args: []string{"--approval-binding", "strict"}, config: "sha", want: "sha", wantErr: config.ErrUnknownApprovalBinding},
		{name: "empty value is refused", args: []string{"--approval-binding", ""}, config: "sha", want: "sha", wantErr: config.ErrUnknownApprovalBinding},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := approvalFlagCmd(t, tt.args...)
			shared := &schemas.Shared{}
			shared.Approvals.Default.ApprovalBinding = tt.config
			shared.Approvals.Default.AllowUnpinnedCommentApprovals = tt.old
			err := applyApprovalFlags(cmd, shared)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if got := shared.Approvals.Default.ResolvedApprovalBinding(); got != tt.want {
				t.Fatalf("binding = %q, want %q", got, tt.want)
			}
		})
	}
}
