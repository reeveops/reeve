package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/config"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/approvals"
)

// addApprovalFlags registers the approval flags on a command that evaluates
// or explains the approvals gate. Each flag mirrors a shared.yaml setting.
func addApprovalFlags(cmd *cobra.Command) {
	cmd.Flags().String("approval-binding", "",
		"How approvals tie to commits: standard | sha | strict_sha. Overrides approvals.default.approval_binding; a stack rule that sets its own value still wins.")
}

// applyApprovalFlags folds the approval flags into the loaded shared config.
// A flag counts only when typed, so an untouched flag never overwrites config.
// It mutates shared in place, like applyCommentFlags, so every caller passes
// the overridden config on.
func applyApprovalFlags(cmd *cobra.Command, shared *schemas.Shared) error {
	f := cmd.Flags()
	if f.Lookup("approval-binding") == nil || !f.Changed("approval-binding") {
		return nil
	}
	if shared == nil {
		return fmt.Errorf("--approval-binding needs a shared config to override; none was loaded")
	}
	v, _ := f.GetString("approval-binding")
	b := approvals.ApprovalBinding(v)
	if v == "" || !approvals.ValidBinding(b) {
		return fmt.Errorf("--approval-binding: %w: %q (valid: %s, %s, %s)", config.ErrUnknownApprovalBinding,
			v, approvals.BindingStandard, approvals.BindingSHA, approvals.BindingStrictSHA)
	}
	d := &shared.Approvals.Default
	d.ApprovalBinding = v
	// The flag replaces the default rule's binding outright, so the retired
	// key on that rule no longer applies and must not trip the both-keys check.
	d.AllowUnpinnedCommentApprovals = nil
	return nil
}
