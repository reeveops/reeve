package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestActionRunBlocksContainNoExpressions(t *testing.T) {
	data := readRepoFile(t, ".github", "actions", "reeve", "action.yml")
	scanner := bufio.NewScanner(strings.NewReader(data))
	inRun := false
	runIndent := 0
	for scanner.Scan() {
		line := scanner.Text()
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if strings.TrimSpace(line) == "run: |" {
			inRun = true
			runIndent = indent
			continue
		}
		if inRun && strings.TrimSpace(line) != "" && indent <= runIndent {
			inRun = false
		}
		if inRun && strings.Contains(line, "${{") {
			t.Errorf("GitHub expression embedded in run script: %s", strings.TrimSpace(line))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewRejectsNegativeParallelism(t *testing.T) {
	t.Parallel()

	cmd := newRunCmd()
	cmd.SetArgs([]string{"preview", "--max-parallel-stacks=-1"})
	err := cmd.Execute()
	if !errors.Is(err, errInvalidMaxParallelStacks) {
		t.Fatalf("negative preview parallelism must be rejected, got %v", err)
	}
}

func TestWorkflowActionsArePinned(t *testing.T) {
	sha := regexp.MustCompile(`^[0-9a-f]{40}$`)
	paths := []string{
		repoPath(t, "action.yml"),
		repoPath(t, ".github", "actions", "reeve", "action.yml"),
	}
	workflows, err := filepath.Glob(repoPath(t, ".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	yamlWorkflows, err := filepath.Glob(repoPath(t, ".github", "workflows", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	workflows = append(workflows, yamlWorkflows...)
	paths = append(paths, workflows...)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		for scanner.Scan() {
			line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(scanner.Text()), "-"))
			if !strings.HasPrefix(line, "uses:") {
				continue
			}
			ref := strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, "uses:")))[0]
			// Self-repository refs resolve to the workflow's exact commit.
			if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "$/") || strings.HasPrefix(ref, "docker://") {
				continue
			}
			at := strings.LastIndexByte(ref, '@')
			if at < 0 || !sha.MatchString(ref[at+1:]) {
				t.Errorf("%s has mutable action ref %q", path, ref)
			}
		}
	}
}

func TestReleaseEmbedsFullCommitForGeneratedWorkflow(t *testing.T) {
	release := readRepoFile(t, ".goreleaser.yaml")
	if !strings.Contains(release, "-X main.commit={{.Commit}}") {
		t.Fatal("release binary must embed the full source commit")
	}
	if strings.Contains(release, "main.commit={{.ShortCommit}}") {
		t.Fatal("short source commits cannot pin a generated workflow")
	}
}

func TestReusableWorkflowContract(t *testing.T) {
	t.Parallel()
	workflow := readRepoFile(t, ".github", "workflows", "reeve.yml")
	for _, want := range []string{
		"workflow_call:",
		"inputs.mode == 'gitops'",
		"inputs.mode == 'drift'",
		"inputs.mode == 'maintenance'",
		"uses: $/.github/actions/reeve",
		"github.event.action == 'created'",
		"startsWith(github.event.comment.body, format('{0} ', inputs.command_prefix))",
		"!contains(inputs.command_prefix, ',')",
		"cancel-in-progress:",
		"opentofu-version:",
		"terraform-version:",
		"reeve_token:",
		"name: Reeve",
		"REEVE_SELF_CHECK_NAMES:",
		"source-ref: ${{ job.workflow_sha }}",
		"source-repository: ${{ job.workflow_repository }}",
		"drift_schedule:",
		"drift-schedule: ${{ inputs.drift_schedule }}",
		"command: maintenance run",
		"group: reeve-maintenance-${{ github.repository_id }}",
	} {
		if !strings.Contains(workflow, want) {
			t.Errorf("reusable workflow is missing %q", want)
		}
	}
	if strings.Contains(workflow, "secrets: inherit") {
		t.Fatal("reusable workflow must map named secrets")
	}
	for _, credential := range []string{
		"pulumi_access_token",
		"pulumi_config_passphrase",
		"terraform_cloud_token",
		"PULUMI_ACCESS_TOKEN",
		"PULUMI_CONFIG_PASSPHRASE",
		"TF_TOKEN_app_terraform_io",
	} {
		if strings.Contains(workflow, credential) {
			t.Errorf("reusable workflow must resolve engine credentials through configured auth providers: found %q", credential)
		}
	}
	if strings.Contains(workflow, "contains(github.event.comment.body") {
		t.Fatal("reusable workflow must not admit commands quoted inside ordinary comments")
	}
	if strings.Contains(workflow, "contains(inputs.command_prefix, ',') ||") {
		t.Fatal("multiple prefixes must not bypass the pre-runner comment gate")
	}
	if strings.Contains(workflow, "pull-requests: write") {
		t.Fatal("reusable workflow must inherit mode-specific caller permissions")
	}
	maintenanceAt := strings.Index(workflow, "  maintenance:")
	if maintenanceAt < 0 {
		t.Fatal("reusable workflow is missing maintenance mode")
	}
	maintenance := workflow[maintenanceAt:]
	for _, unwanted := range []string{"pulumi-version:", "opentofu-version:", "terraform-version:"} {
		if strings.Contains(maintenance, unwanted) {
			t.Errorf("maintenance mode must not install an IaC engine: found %q", unwanted)
		}
	}
	implementation := readRepoFile(t, ".github", "actions", "reeve", "action.yml")
	if !strings.Contains(implementation, "persist-credentials: false") {
		t.Fatal("composite action checkout must not persist credentials")
	}
	action := implementation
	for _, want := range []string{"Install Pulumi CLI", "Install OpenTofu CLI", "Install Terraform CLI"} {
		if !strings.Contains(action, want) {
			t.Errorf("composite action is missing %q", want)
		}
		if strings.Index(action, "name: Classify event") > strings.Index(action, "name: "+want) {
			t.Errorf("%s must run after event classification", want)
		}
	}
	for _, want := range []string{"tofu_wrapper: false", "terraform_wrapper: false"} {
		if !strings.Contains(action, want) {
			t.Errorf("composite action is missing %q", want)
		}
	}
}

func TestPublicActionForwardsInputs(t *testing.T) {
	t.Parallel()
	wrapper := readRepoFile(t, "action.yml")
	implementation := readRepoFile(t, ".github", "actions", "reeve", "action.yml")
	if !strings.Contains(wrapper, "uses: $/.github/actions/reeve") {
		t.Fatal("public action must invoke the pinned internal implementation")
	}
	for _, want := range []string{
		"source-ref: ${{ github.action_ref }}",
		"source-repository: ${{ github.action_repository }}",
	} {
		if !strings.Contains(wrapper, want) {
			t.Errorf("public action is missing source identity %q", want)
		}
	}
	for _, input := range []string{
		"command", "root", "pulumi-version", "opentofu-version", "terraform-version",
		"github-token", "slack-token", "gcp-workload-identity-provider", "gcp-service-account",
		"extra-args", "drift-schedule", "drift-pattern", "drift-if-stale",
		"allowed-associations", "command-prefix", "run-on-approval", "log-level",
	} {
		if !strings.Contains(implementation, "  "+input+":") {
			t.Errorf("internal action is missing input %q", input)
		}
		if !strings.Contains(wrapper, input+": ${{ inputs."+input+" }}") {
			t.Errorf("public action does not forward input %q", input)
		}
	}
}

func TestActionInputsCannotExecuteShellSyntax(t *testing.T) {
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	dir := t.TempDir()
	marker := filepath.Join(dir, "injected")
	argsPath := filepath.Join(dir, "args")
	fake := filepath.Join(dir, "reeve")
	fakeBody := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGS_OUT\"\n"
	if err := os.WriteFile(fake, []byte(fakeBody), 0o700); err != nil {
		t.Fatal(err)
	}

	// #nosec G204 -- bash executes the repository-owned action script; hostile text is supplied only through env.
	cmd := exec.Command("bash", "-c", script)
	for key, value := range map[string]string{
		"GITHUB_WORKSPACE":           dir,
		"GITHUB_EVENT_NAME":          "workflow_dispatch",
		"REEVE_BIN":                  fake,
		"REEVE_INPUT_ROOT":           dir,
		"REEVE_INPUT_COMMAND":        "lint",
		"REEVE_INPUT_EXTRA_ARGS":     "$(touch " + marker + ") ; touch " + marker,
		"REEVE_ALLOWED_ASSOCIATIONS": "OWNER",
		"REEVE_COMMAND_PREFIXES":     "/reeve",
		"REEVE_DISPATCH_COMMAND":     "lint",
		"REEVE_DISPATCH_AUTO_ARGS":   "[]",
		"REEVE_DISPATCH_UNLOCK_REF":  "",
		"REEVE_DISPATCH_BREAK_GLASS": "false",
		"ARGS_OUT":                   argsPath,
	} {
		t.Setenv(key, value)
	}
	cmd.Env = os.Environ()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("action script failed: %v\n%s", err, output)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("input text executed as shell syntax: %v", err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "$(touch") {
		t.Fatalf("hostile text was not passed as inert argv: %q", args)
	}
}

func TestActionDriftScopeInputs(t *testing.T) {
	tests := []struct {
		name      string
		command   string
		schedule  string
		pattern   string
		ifStale   string
		want      []string
		wantError bool
	}{
		{
			name:     "named schedule and freshness",
			command:  "drift run",
			schedule: "critical fleet",
			ifStale:  "true",
			want:     []string{"drift", "run", "--schedule", "critical fleet", "--if-stale"},
		},
		{
			name:    "pattern shard",
			command: "drift run",
			pattern: "prod/*",
			ifStale: "false",
			want:    []string{"drift", "run", "--pattern", "prod/*"},
		},
		{
			name:      "mutually exclusive scope",
			command:   "drift run",
			schedule:  "critical",
			pattern:   "prod/*",
			ifStale:   "false",
			wantError: true,
		},
		{
			name:      "invalid boolean",
			command:   "drift run",
			ifStale:   "sometimes",
			wantError: true,
		},
		{
			name:      "scope on non-drift command",
			command:   "lint",
			schedule:  "critical",
			ifStale:   "false",
			wantError: true,
		},
		{
			name:      "multiline schedule",
			command:   "drift run",
			schedule:  "critical\nother",
			ifStale:   "false",
			wantError: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, output, err := runActionDrift(t, tt.command, tt.schedule, tt.pattern, tt.ifStale)
			if tt.wantError {
				if err == nil {
					t.Fatalf("want error, got args %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("run action: %v\n%s", err, output)
			}
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Fatalf("args = %q, want %q", got, tt.want)
			}
		})
	}
}

func runActionDrift(t *testing.T, command, schedule, pattern, ifStale string) ([]string, string, error) {
	t.Helper()
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	argsPath := filepath.Join(dir, "args")
	fake := filepath.Join(dir, "reeve")
	if err := os.WriteFile(eventPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGS_OUT\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	// #nosec G204 -- bash executes the repository-owned action script with fixed test inputs.
	cmd := exec.Command("bash", "-c", script)
	for key, value := range map[string]string{
		"GITHUB_WORKSPACE":           dir,
		"GITHUB_EVENT_NAME":          "workflow_dispatch",
		"GITHUB_EVENT_PATH":          eventPath,
		"REEVE_BIN":                  fake,
		"REEVE_INPUT_ROOT":           dir,
		"REEVE_INPUT_EXTRA_ARGS":     "",
		"REEVE_DRIFT_SCHEDULE":       schedule,
		"REEVE_DRIFT_PATTERN":        pattern,
		"REEVE_DRIFT_IF_STALE":       ifStale,
		"REEVE_ALLOWED_ASSOCIATIONS": "OWNER",
		"REEVE_COMMAND_PREFIXES":     "/reeve",
		"REEVE_DISPATCH_COMMAND":     command,
		"REEVE_DISPATCH_AUTO_ARGS":   "[]",
		"REEVE_DISPATCH_UNLOCK_REF":  "",
		"REEVE_DISPATCH_BREAK_GLASS": "false",
		"ARGS_OUT":                   argsPath,
	} {
		t.Setenv(key, value)
	}
	cmd.Env = os.Environ()
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, string(output), err
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		return nil, string(output), err
	}
	return strings.Split(strings.TrimSuffix(string(args), "\n"), "\n"), string(output), nil
}

func TestActionClassifier(t *testing.T) {
	tests := []struct {
		name          string
		eventName     string
		eventJSON     string
		command       string
		runOnApproval string
		wantRun       bool
		wantCommand   string
		wantArgs      []string
		wantUnlockRef string
	}{
		{
			name:      "ordinary comment",
			eventName: "issue_comment",
			eventJSON: `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"looks good","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
		},
		{
			name:      "plain issue command",
			eventName: "issue_comment",
			eventJSON: `{"action":"created","issue":{"number":42},"comment":{"body":"/reeve apply","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
		},
		{
			name:      "bot command",
			eventName: "issue_comment",
			eventJSON: `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve apply","author_association":"OWNER","user":{"type":"Bot","login":"reeve[bot]"}}}`,
		},
		{
			name:      "unauthorized command",
			eventName: "issue_comment",
			eventJSON: `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve apply","author_association":"NONE","user":{"type":"User","login":"stranger"}}}`,
		},
		{
			name:      "unknown command",
			eventName: "issue_comment",
			eventJSON: `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve deploy","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
		},
		{
			name:      "irrelevant pull request action",
			eventName: "pull_request",
			eventJSON: `{"action":"labeled","pull_request":{"number":42}}`,
		},
		{
			name:          "review disabled",
			eventName:     "pull_request_review",
			eventJSON:     `{"action":"submitted","review":{"state":"approved","author_association":"OWNER"}}`,
			runOnApproval: "false",
		},
		{
			name:          "authorized review",
			eventName:     "pull_request_review",
			eventJSON:     `{"action":"submitted","review":{"state":"approved","author_association":"OWNER"}}`,
			runOnApproval: "true",
			wantRun:       true,
			wantCommand:   "approved",
		},
		{
			name:      "edited command",
			eventName: "issue_comment",
			eventJSON: `{"action":"edited","issue":{"pull_request":{}},"comment":{"body":"/reeve apply","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
		},
		{
			name:        "authorized apply flags",
			eventName:   "issue_comment",
			eventJSON:   `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve apply --force --refresh","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
			wantRun:     true,
			wantCommand: "apply",
			wantArgs:    []string{"--trigger-source", "comment", "--force", "--refresh"},
		},
		{
			name:        "CRLF apply flags",
			eventName:   "issue_comment",
			eventJSON:   `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve apply --force\r\nquoted text","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
			wantRun:     true,
			wantCommand: "apply",
			wantArgs:    []string{"--trigger-source", "comment", "--force"},
		},
		{
			name:        "refresh flags",
			eventName:   "issue_comment",
			eventJSON:   `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve refresh --dry-run --all","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
			wantRun:     true,
			wantCommand: "refresh",
			wantArgs:    []string{"--dry-run", "--all"},
		},
		{
			name:          "scoped unlock",
			eventName:     "issue_comment",
			eventJSON:     `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve unlock project/prod --force","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
			wantRun:       true,
			wantCommand:   "unlock",
			wantArgs:      []string{"--force"},
			wantUnlockRef: "project/prod",
		},
		{
			name:        "scoped explain",
			eventName:   "issue_comment",
			eventJSON:   `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve explain project/prod","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
			wantRun:     true,
			wantCommand: "run explain",
			wantArgs:    []string{"--stack", "project/prod"},
		},
		{
			name:        "break glass reaches cli parser",
			eventName:   "issue_comment",
			eventJSON:   `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve breakglass \"incident 42\" apply","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`,
			wantRun:     true,
			wantCommand: "apply",
			wantArgs:    []string{"--break-glass"},
		},
		{
			name:        "merged pull request",
			eventName:   "pull_request",
			eventJSON:   `{"action":"closed","pull_request":{"number":42,"merged":true}}`,
			wantRun:     true,
			wantCommand: "apply",
			wantArgs:    []string{"--trigger-source", "merge"},
		},
		{
			name:        "explicit scheduled command",
			eventName:   "schedule",
			eventJSON:   `{}`,
			command:     "drift run",
			wantRun:     true,
			wantCommand: "drift run",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dispatch := classifyActionEvent(t, tt.eventName, tt.eventJSON, tt.command, tt.runOnApproval)
			if dispatch.Run != tt.wantRun || dispatch.Command != tt.wantCommand {
				t.Fatalf("dispatch = %+v, want run=%v command=%q", dispatch, tt.wantRun, tt.wantCommand)
			}
			if strings.Join(dispatch.Args, " ") != strings.Join(tt.wantArgs, " ") {
				t.Fatalf("args = %q, want %q", dispatch.Args, tt.wantArgs)
			}
			if dispatch.UnlockRef != tt.wantUnlockRef {
				t.Fatalf("unlock ref = %q, want %q", dispatch.UnlockRef, tt.wantUnlockRef)
			}
		})
	}
}

// classifyEventRefusal runs the classifier expecting a refusal: a non-zero
// exit with the reason on stderr.
func classifyEventRefusal(t *testing.T, eventName, eventJSON, command string) string {
	t.Helper()
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	outputPath := filepath.Join(dir, "output")
	if err := os.WriteFile(eventPath, []byte(eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	script := repoPath(t, ".github", "scripts", "classify-event.sh")
	// #nosec G204 -- the executable is a repository-owned script and fixtures travel through environment variables.
	cmd := exec.Command(script)
	for key, value := range map[string]string{
		"GITHUB_OUTPUT":              outputPath,
		"GITHUB_EVENT_NAME":          eventName,
		"GITHUB_EVENT_PATH":          eventPath,
		"REEVE_INPUT_COMMAND":        command,
		"REEVE_RUN_ON_APPROVAL":      "false",
		"REEVE_ALLOWED_ASSOCIATIONS": "OWNER,MEMBER,COLLABORATOR",
		"REEVE_COMMAND_PREFIXES":     "/reeve",
	} {
		t.Setenv(key, value)
	}
	cmd.Env = os.Environ()
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("event must be refused (exit non-zero), but the classifier exited 0 with output:\n%s", output)
	}
	// Nothing may dispatch off a refused event: no run=true in
	// GITHUB_OUTPUT. The file may not exist at all - a refused run writes
	// no dispatch.
	if out, rerr := os.ReadFile(outputPath); rerr != nil && !os.IsNotExist(rerr) {
		t.Fatalf("read the classifier output file: %v", rerr)
	} else if rerr == nil && strings.Contains(string(out), "run=true") {
		t.Fatalf("a refused run must leave no run=true in GITHUB_OUTPUT: %s", out)
	}
	return string(output)
}

// TestExplicitCommandOnCommentEventsIsGated asserts that an explicit
// `command` input no longer skips the actor gates on comment events. The
// explicit-command path used to return before the bot and association
// checks, so anything able to influence a workflow input ran as if the
// actor were pre-trusted.
func TestExplicitCommandOnCommentEventsIsGated(t *testing.T) {
	commentEvent := func(assoc, typ, login string) string {
		return `{"action":"created","issue":{"pull_request":{}},"comment":{"author_association":"` + assoc + `","user":{"type":"` + typ + `","login":"` + login + `"}}}`
	}
	reviewEvent := func(assoc, typ, login string) string {
		return `{"action":"submitted","review":{"author_association":"` + assoc + `","user":{"type":"` + typ + `","login":"` + login + `"},"state":"approved"}}`
	}

	cases := []struct {
		name       string
		eventName  string
		eventJSON  string
		wantRefuse string
	}{
		{"issue_comment NONE is refused", "issue_comment", commentEvent("NONE", "User", "operator"),
			"drift run refused: @operator has association NONE; allowed: OWNER,MEMBER,COLLABORATOR."},
		{"issue_comment bot is refused", "issue_comment", commentEvent("MEMBER", "Bot", "acme-bot"),
			"drift run refused: @acme-bot is a bot (self-trigger guard); only a human may pass command."},
		{"pull_request_review NONE is refused", "pull_request_review", reviewEvent("NONE", "User", "operator"),
			"drift run refused: @operator has association NONE; allowed: OWNER,MEMBER,COLLABORATOR."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := classifyEventRefusal(t, c.eventName, c.eventJSON, "drift run")
			if !strings.Contains(out, c.wantRefuse) {
				t.Fatalf("refusal output must name the command, actor, association, and allowlist:\nwant: %s\ngot:  %s", c.wantRefuse, out)
			}
		})
	}

	// An authorized human still dispatches on a comment event.
	commentMember := commentEvent("MEMBER", "User", "operator")
	if dispatch := classifyActionEvent(t, "issue_comment", commentMember, "drift run", "false"); !dispatch.Run || dispatch.Command != "drift run" {
		t.Fatalf("authorized human on issue_comment must dispatch, got run=%v command=%q", dispatch.Run, dispatch.Command)
	}

	// Workflow-owned events keep dispatching an explicit command.
	for _, name := range []string{"workflow_dispatch", "schedule"} {
		if dispatch := classifyActionEvent(t, name, `{}`, "drift run", "false"); !dispatch.Run || dispatch.Command != "drift run" {
			t.Fatalf("%s must dispatch an explicit command, got run=%v command=%q", name, dispatch.Run, dispatch.Command)
		}
	}
}

func TestActionHeavyStepsUseDispatchGuard(t *testing.T) {
	action := readRepoFile(t, ".github", "actions", "reeve", "action.yml")
	for _, name := range []string{
		"Resolve immutable workload revision",
		"Hash reeve source",
		"Restore reeve asset cache",
		"Classify prebuilt binary eligibility",
		"Install cosign for binary verification",
		"Fetch prebuilt binary",
		"Stage Go cache metadata",
		"Set up Go (from reeve's go.mod)",
		"Build reeve",
		"Save reeve asset cache",
		"Add reeve to PATH",
		"Checkout workload",
		"Verify immutable workload revision",
		"Authenticate to GCP",
		"Install Pulumi CLI",
		"Install OpenTofu CLI",
		"Install Terraform CLI",
		"Run reeve",
	} {
		marker := "- name: " + name
		start := strings.Index(action, marker)
		if start < 0 {
			t.Fatalf("missing action step %q", name)
		}
		rest := action[start+len(marker):]
		end := strings.Index(rest, "\n    - name:")
		if end >= 0 {
			rest = rest[:end]
		}
		if !strings.Contains(rest, "steps.reeve-dispatch.outputs.run == 'true'") {
			t.Errorf("action step %q is not guarded by early dispatch", name)
		}
	}
}

func TestActionUsesImmutableWorkloadRevision(t *testing.T) {
	t.Parallel()
	action := readRepoFile(t, ".github", "actions", "reeve", "action.yml")
	for _, want := range []string{
		"ref: ${{ steps.reeve-workload.outputs.sha }}",
		"persist-credentials: false",
		"REEVE_EXPECTED_HEAD_SHA:",
		"resolve-workload-ref.sh\" verify",
		"HEAD_ARGS+=(--sha \"$REEVE_WORKLOAD_SHA\")",
	} {
		if !strings.Contains(action, want) {
			t.Errorf("action is missing immutable workload binding %q", want)
		}
	}
	if strings.Contains(action, "refs/pull/") {
		t.Fatal("action must not checkout a moving pull request ref")
	}
}

func TestResolveWorkloadRevision(t *testing.T) {
	const eventHead = "1111111111111111111111111111111111111111"
	const apiHead = "2222222222222222222222222222222222222222"
	const scheduledHead = "3333333333333333333333333333333333333333"
	tests := []struct {
		name         string
		eventName    string
		eventJSON    string
		githubSHA    string
		curlResponse string
		wantSHA      string
		wantPR       string
		wantIsPR     string
	}{
		{
			name:      "pull request payload",
			eventName: "pull_request",
			eventJSON: `{"pull_request":{"number":17,"head":{"sha":"` + eventHead + `"}}}`,
			wantSHA:   eventHead,
			wantPR:    "17",
			wantIsPR:  "true",
		},
		{
			name:         "issue comment API snapshot",
			eventName:    "issue_comment",
			eventJSON:    `{"issue":{"number":18,"pull_request":{}}}`,
			curlResponse: `{"head":{"sha":"` + apiHead + `"}}`,
			wantSHA:      apiHead,
			wantPR:       "18",
			wantIsPR:     "true",
		},
		{
			name:      "scheduled commit",
			eventName: "schedule",
			eventJSON: `{}`,
			githubSHA: scheduledHead,
			wantSHA:   scheduledHead,
			wantIsPR:  "false",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runWorkloadResolver(t, "resolve", tt.eventName, tt.eventJSON, tt.githubSHA, tt.curlResponse, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got["sha"] != tt.wantSHA || got["pr_number"] != tt.wantPR || got["is_pr"] != tt.wantIsPR {
				t.Fatalf("outputs = %#v, want sha=%s pr=%s is_pr=%s", got, tt.wantSHA, tt.wantPR, tt.wantIsPR)
			}
		})
	}
}

func TestVerifyWorkloadRevision(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.name", "Reeve Test")
	runGit(t, repo, "config", "user.email", "reeve@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "fixture"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "fixture")
	runGit(t, repo, "commit", "-qm", "fixture")
	head := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	moved := strings.Repeat("b", 40)

	tests := []struct {
		name         string
		expected     string
		isPR         string
		curlResponse string
		wantError    string
	}{
		{name: "matching checkout and PR", expected: head, isPR: "true", curlResponse: `{"head":{"sha":"` + head + `"}}`},
		{name: "PR moved", expected: head, isPR: "true", curlResponse: `{"head":{"sha":"` + moved + `"}}`, wantError: "pull request head moved"},
		{name: "checkout mismatch", expected: strings.Repeat("a", 40), isPR: "false", wantError: "checkout is"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runWorkloadResolver(t, "verify", "issue_comment", `{"issue":{"number":18,"pull_request":{}}}`, "", tt.curlResponse, map[string]string{
				"REEVE_WORKLOAD_SHA":   tt.expected,
				"REEVE_WORKLOAD_PR":    "18",
				"REEVE_WORKLOAD_IS_PR": tt.isPR,
				"REEVE_WORKLOAD_ROOT":  repo,
			})
			switch {
			case tt.wantError == "" && err != nil:
				t.Fatal(err)
			case tt.wantError != "" && (err == nil || !strings.Contains(err.Error(), tt.wantError)):
				t.Fatalf("verify error = %v, want text %q", err, tt.wantError)
			}
		})
	}
}

func TestActionPreviewRouting(t *testing.T) {
	tests := []struct {
		name      string
		eventName string
		eventJSON string
		want      []string
	}{
		{
			name:      "plan comment marks explicit request",
			eventName: "issue_comment",
			eventJSON: `{
				"action":"created",
				"issue":{"number":42,"pull_request":{}},
				"comment":{"body":"/reeve plan","author_association":"OWNER","user":{"type":"User","login":"operator"}}
			}`,
			want: []string{"run", "preview", "--pr", "42", "--run-url", "https://github.com/org/repo/actions/runs/123", "--plan-requested"},
		},
		{
			name:      "push preview omits explicit request",
			eventName: "pull_request",
			eventJSON: `{
				"action":"synchronize",
				"pull_request":{"number":42}
			}`,
			want: []string{"run", "preview", "--pr", "42", "--run-url", "https://github.com/org/repo/actions/runs/123"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runActionPreview(t, tt.eventName, tt.eventJSON)
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Fatalf("preview args = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPlanRequestedFlagIsPreviewOnly(t *testing.T) {
	t.Parallel()

	runCmd := newRunCmd()
	preview, _, err := runCmd.Find([]string{"preview"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Flags().Lookup("plan-requested") == nil {
		t.Fatal("run preview is missing --plan-requested")
	}
	for _, name := range []string{"apply", "refresh"} {
		cmd, _, err := runCmd.Find([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		if cmd.Flags().Lookup("plan-requested") != nil {
			t.Fatalf("run %s unexpectedly accepts --plan-requested", name)
		}
	}
}

func runActionPreview(t *testing.T, eventName, eventJSON string) []string {
	t.Helper()
	dispatch := classifyActionEvent(t, eventName, eventJSON, "", "false")
	if !dispatch.Run {
		t.Fatal("preview event was skipped by classifier")
	}
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	argsPath := filepath.Join(dir, "args")
	fake := filepath.Join(dir, "reeve")
	if err := os.WriteFile(eventPath, []byte(eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGS_OUT\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	// #nosec G204 -- bash executes the repository-owned action script with a fixed event fixture.
	cmd := exec.Command("bash", "-c", script)
	for key, value := range map[string]string{
		"GITHUB_WORKSPACE":           dir,
		"GITHUB_EVENT_NAME":          eventName,
		"GITHUB_EVENT_PATH":          eventPath,
		"GITHUB_SERVER_URL":          "https://github.com",
		"GITHUB_REPOSITORY":          "org/repo",
		"GITHUB_RUN_ID":              "123",
		"REEVE_BIN":                  fake,
		"REEVE_INPUT_ROOT":           dir,
		"REEVE_INPUT_COMMAND":        "",
		"REEVE_INPUT_EXTRA_ARGS":     "",
		"REEVE_ALLOWED_ASSOCIATIONS": "OWNER",
		"REEVE_COMMAND_PREFIXES":     "/reeve",
		"REEVE_DISPATCH_COMMAND":     dispatch.Command,
		"REEVE_DISPATCH_AUTO_ARGS":   mustJSON(t, dispatch.Args),
		"REEVE_DISPATCH_UNLOCK_REF":  dispatch.UnlockRef,
		"REEVE_DISPATCH_BREAK_GLASS": "false",
		"ARGS_OUT":                   argsPath,
	} {
		t.Setenv(key, value)
	}
	cmd.Env = os.Environ()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("action script failed: %v\n%s", err, output)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(args))
}

type actionDispatch struct {
	Run       bool
	Command   string
	Args      []string
	UnlockRef string
}

func classifyActionEvent(t *testing.T, eventName, eventJSON, command, runOnApproval string) actionDispatch {
	t.Helper()
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	outputPath := filepath.Join(dir, "output")
	if err := os.WriteFile(eventPath, []byte(eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if runOnApproval == "" {
		runOnApproval = "false"
	}

	script := repoPath(t, ".github", "scripts", "classify-event.sh")
	// #nosec G204 -- the executable is a repository-owned script and fixtures travel through environment variables.
	cmd := exec.Command(script)
	for key, value := range map[string]string{
		"GITHUB_OUTPUT":              outputPath,
		"GITHUB_EVENT_NAME":          eventName,
		"GITHUB_EVENT_PATH":          eventPath,
		"REEVE_INPUT_COMMAND":        command,
		"REEVE_RUN_ON_APPROVAL":      runOnApproval,
		"REEVE_ALLOWED_ASSOCIATIONS": "OWNER,MEMBER,COLLABORATOR",
		"REEVE_COMMAND_PREFIXES":     "/reeve",
	} {
		t.Setenv(key, value)
	}
	cmd.Env = os.Environ()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("classifier failed: %v\n%s", err, output)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	var args []string
	if err := json.Unmarshal([]byte(values["auto_args"]), &args); err != nil {
		t.Fatalf("parse classifier args %q: %v", values["auto_args"], err)
	}
	return actionDispatch{
		Run:       values["run"] == "true",
		Command:   values["command"],
		Args:      args,
		UnlockRef: values["unlock_ref"],
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// classifyActionEventExpectRefusal runs the classifier the same way
// classifyActionEvent does, but expects the script to refuse the dispatch:
// a non-zero exit with the refusal on stderr. An unknown comment argument
// used to be silently ignored, so a typo like --dry-rnu turned a dry run
// into a writing command. The job must go red and say so.
func classifyActionEventExpectRefusal(t *testing.T, eventName, eventJSON, command, runOnApproval string) string {
	t.Helper()
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	outputPath := filepath.Join(dir, "output")
	if err := os.WriteFile(eventPath, []byte(eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if runOnApproval == "" {
		runOnApproval = "false"
	}

	script := repoPath(t, ".github", "scripts", "classify-event.sh")
	// #nosec G204 -- the executable is a repository-owned script and fixtures travel through environment variables.
	cmd := exec.Command(script)
	for key, value := range map[string]string{
		"GITHUB_OUTPUT":              outputPath,
		"GITHUB_EVENT_NAME":          eventName,
		"GITHUB_EVENT_PATH":          eventPath,
		"REEVE_INPUT_COMMAND":        command,
		"REEVE_RUN_ON_APPROVAL":      runOnApproval,
		"REEVE_ALLOWED_ASSOCIATIONS": "OWNER,MEMBER,COLLABORATOR",
		"REEVE_COMMAND_PREFIXES":     "/reeve",
	} {
		t.Setenv(key, value)
	}
	cmd.Env = os.Environ()
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("unknown argument must refuse the dispatch (exit non-zero), but the classifier exited 0 with output:\n%s", output)
	}
	// The refusal must leave NOTHING behind: no run=true in GITHUB_OUTPUT -
	// nothing downstream may dispatch off a refused command. The file may
	// not exist at all: a refused run never writes the dispatch.
	if out, rerr := os.ReadFile(outputPath); rerr != nil && !os.IsNotExist(rerr) {
		t.Fatalf("read the classifier output file: %v", rerr)
	} else if rerr == nil && strings.Contains(string(out), "run=true") {
		t.Fatalf("a refused command must leave no run=true in GITHUB_OUTPUT: %s", out)
	}
	return string(output)
}

// TestClassifierRefusesUnknownCommentArgs asserts both halves of the failure
// rule for the strict comment parser: the dispatch is refused (non-zero
// exit, nothing downstream) AND the refusal names the verb, the failing
// argument, and the set the verb accepts.
func TestClassifierRefusesUnknownCommentArgs(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		verb     string
		arg      string
		accepted string
	}{
		{"typo flag on refresh", "/reeve refresh --dry-rnu", "refresh", "--dry-rnu", "--dry-run, dry-run, --all, all"},
		{"value-form dry-run on refresh", "/reeve refresh --dry-run=true", "refresh", "--dry-run=true", "--dry-run, dry-run, --all, all"},
		{"unknown flag on apply", "/reeve apply --typo", "apply", "--typo", "--force, force, --refresh"},
		{"typo flag on unlock", "/reeve unlock project/prod --froce", "unlock", "--froce", "--force, force, <project/stack> (at most one)"},
		{"slash-less positional on unlock", "/reeve unlock prod", "unlock", "prod", "--force, force, <project/stack> (at most one)"},
		{"flag on preview", "/reeve preview --force", "preview", "--force", "(no arguments)"},
		{"flag on explain", "/reeve explain --all", "explain", "--all", "<project/stack> (at most one)"},
		{"flag on ready", "/reeve ready --dry-run", "ready", "--dry-run", "(no arguments)"},
		{"backtick and mention stripped", "/reeve apply --x`@bob", "apply", "--xbob", "--force, force, --refresh"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eventJSON := `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"` + c.body + `","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`
			out := classifyActionEventExpectRefusal(t, "issue_comment", eventJSON, "", "false")
			want := fmt.Sprintf("/reeve %s refused: unknown argument `%s`. Accepted: %s.", c.verb, c.arg, c.accepted)
			if !strings.Contains(out, want) {
				t.Fatalf("refusal output must name verb, argument, and accepted set:\nwant: %s\ngot:  %s", want, out)
			}
		})
	}
}

// TestClassifierStillAcceptsKnownVerbArgs guards against over-refusing:
// every documented argument form still dispatches.
func TestClassifierStillAcceptsKnownVerbArgs(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantCommand  string
		wantContains []string
	}{
		{"apply with force and refresh", "/reeve apply --force --refresh", "apply", []string{"--force", "--refresh"}},
		{"apply bare force alias", "/reeve apply force", "apply", []string{"--force"}},
		{"refresh with dry-run and all", "/reeve refresh --dry-run --all", "refresh", []string{"--dry-run", "--all"}},
		{"refresh bare aliases", "/reeve refresh dry-run all", "refresh", []string{"--dry-run", "--all"}},
		{"unlock with ref and force", "/reeve unlock project/prod --force", "unlock", []string{"--force"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eventJSON := `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"` + c.body + `","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`
			dispatch := classifyActionEvent(t, "issue_comment", eventJSON, "", "false")
			if !dispatch.Run || dispatch.Command != c.wantCommand {
				t.Fatalf("dispatch = run=%v command=%q, want run=true command=%q", dispatch.Run, dispatch.Command, c.wantCommand)
			}
			got := strings.Join(dispatch.Args, " ")
			for _, want := range c.wantContains {
				if !strings.Contains(" "+got+" ", " "+want+" ") {
					t.Fatalf("args %q must contain %q", got, want)
				}
			}
		})
	}
}

func TestBinaryFetchRejectsMissingSignatureVerifier(t *testing.T) {
	script := repoPath(t, ".github", "scripts", "fetch-binary.sh")
	sums := filepath.Join(t.TempDir(), "checksums.txt")
	if err := os.WriteFile(sums, []byte("unused"), 0o600); err != nil {
		t.Fatal(err)
	}
	// #nosec G204 -- bash sources the repository-owned helper with fixed test arguments.
	cmd := exec.Command("bash", "-c", `source "$1"; if verify_signature "$2" "$3" 're' 'release.yml@refs/tags/v0.9.0' 'version v0.9.0'; then exit 9; fi`,
		"test", script, sums, filepath.Join(t.TempDir(), "missing.bundle"))
	cmd.Env = []string{"PATH=/nonexistent"}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("missing verifier must be a handled verification failure: %v\n%s", err, output)
	}
	// The refusal names the artifact, the required identity, and the next step.
	for _, want := range []string{"version v0.9.0", "release.yml@refs/tags/v0.9.0"} {
		if !strings.Contains(string(output), want) {
			t.Fatalf("the verification refusal must name the identity rule (%q):\n%s", want, output)
		}
	}
}

func extractRunReeveScript(t *testing.T, action string) string {
	t.Helper()
	lines := strings.Split(action, "\n")
	seenStep := false
	for i, line := range lines {
		if strings.TrimSpace(line) == "- name: Run reeve" {
			seenStep = true
			continue
		}
		if !seenStep || strings.TrimSpace(line) != "run: |" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		var body []string
		for _, candidate := range lines[i+1:] {
			candidateIndent := len(candidate) - len(strings.TrimLeft(candidate, " "))
			if strings.TrimSpace(candidate) != "" && candidateIndent <= indent {
				break
			}
			if len(candidate) >= indent+2 {
				candidate = candidate[indent+2:]
			}
			body = append(body, candidate)
		}
		return strings.Join(body, "\n")
	}
	t.Fatal("Run reeve script not found")
	return ""
}

func runWorkloadResolver(t *testing.T, mode, eventName, eventJSON, githubSHA, curlResponse string, extraEnv map[string]string) (map[string]string, error) {
	t.Helper()
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	outputPath := filepath.Join(dir, "output")
	responsePath := filepath.Join(dir, "response.json")
	if err := os.WriteFile(eventPath, []byte(eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(responsePath, []byte(curlResponse), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(dir, "bin")
	if err := os.Mkdir(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte("#!/bin/sh\ncat \"$FAKE_CURL_RESPONSE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	script := repoPath(t, ".github", "scripts", "resolve-workload-ref.sh")
	// #nosec G204 -- the executable is a repository-owned script and all fixtures travel through environment variables.
	cmd := exec.Command(script, mode)
	env := append(isolatedGitEnv(),
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GITHUB_OUTPUT="+outputPath,
		"GITHUB_EVENT_NAME="+eventName,
		"GITHUB_EVENT_PATH="+eventPath,
		"GITHUB_REPOSITORY=org/repo",
		"GITHUB_API_URL=https://api.github.test",
		"GITHUB_TOKEN=test-token",
		"GITHUB_SHA="+githubSHA,
		"FAKE_CURL_RESPONSE="+responsePath,
	)
	for key, value := range extraEnv {
		env = append(env, key+"="+value)
	}
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", strings.TrimSpace(string(output)), err)
	}
	values := map[string]string{}
	data, readErr := os.ReadFile(outputPath)
	if readErr != nil {
		if mode == "verify" && os.IsNotExist(readErr) {
			return values, nil
		}
		t.Fatal(readErr)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	return values, nil
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// #nosec G204 -- tests execute git with fixed arguments against a temporary repository.
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = isolatedGitEnv()
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return string(output)
}

func isolatedGitEnv() []string {
	repositoryVars := map[string]struct{}{
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": {},
		"GIT_COMMON_DIR":                   {},
		"GIT_DIR":                          {},
		"GIT_GRAFT_FILE":                   {},
		"GIT_IMPLICIT_WORK_TREE":           {},
		"GIT_INDEX_FILE":                   {},
		"GIT_NO_REPLACE_OBJECTS":           {},
		"GIT_OBJECT_DIRECTORY":             {},
		"GIT_PREFIX":                       {},
		"GIT_REPLACE_REF_BASE":             {},
		"GIT_SHALLOW_FILE":                 {},
		"GIT_WORK_TREE":                    {},
	}
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, found := repositoryVars[key]; !found {
			env = append(env, entry)
		}
	}
	return env
}

func readRepoFile(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(repoPath(t, parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func repoPath(t *testing.T, parts ...string) string {
	t.Helper()
	root := filepath.Join("..", "..")
	return filepath.Join(append([]string{root}, parts...)...)
}

// TestClassifierRefusalIsPostedAsPRReply pins the reviewer-visible half of
// the refusal: a refused comment command fails the job AND posts the
// refusal (command received, rule, accepted forms) as a reply on the PR.
// The posting is best effort; the refused job stays red either way.
func TestClassifierRefusalIsPostedAsPRReply(t *testing.T) {
	dir := t.TempDir()
	curlLog := filepath.Join(dir, "curl.calls")
	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	curlScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CURL_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(curlScript), 0o700); err != nil {
		t.Fatal(err)
	}

	eventPath := filepath.Join(dir, "event.json")
	event := `{"action":"created","issue":{"number":7,"pull_request":{}},"comment":{"body":"/reeve preview --force","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`
	if err := os.WriteFile(eventPath, []byte(event), 0o600); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(dir, "output")

	script := repoPath(t, ".github", "scripts", "classify-event.sh")
	// #nosec G204 -- the executable is a repository-owned script; PATH is prefixed with a fake-curl dir and fixtures travel through environment variables.
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(),
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CURL_LOG="+curlLog,
		"REEVE_REFUSAL_TOKEN=fake-token",
		"GITHUB_REPOSITORY=o/r",
		"GITHUB_API_URL=https://api.example.invalid",
		"GITHUB_EVENT_NAME=issue_comment",
		"GITHUB_EVENT_PATH="+eventPath,
		"GITHUB_OUTPUT="+outputPath,
		"REEVE_ALLOWED_ASSOCIATIONS=OWNER,MEMBER,COLLABORATOR",
		"REEVE_COMMAND_PREFIXES=/reeve",
		"REEVE_RUN_ON_APPROVAL=false",
	)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the refused command must fail the job, got exit 0:\n%s", output)
	}
	const refusal = "/reeve preview refused: unknown argument `--force`. Accepted: (no arguments). Nothing ran."
	if !strings.Contains(string(output), refusal) {
		t.Fatalf("job log must carry the refusal:\nwant: %s\ngot:  %s", refusal, output)
	}

	// Nothing downstream may dispatch off a refused command: no run=true
	// in GITHUB_OUTPUT. The file may not exist at all: a refused run never
	// writes the dispatch.
	if out, rerr := os.ReadFile(outputPath); rerr != nil && !os.IsNotExist(rerr) {
		t.Fatalf("read the classifier output file: %v", rerr)
	} else if rerr == nil && strings.Contains(string(out), "run=true") {
		t.Fatalf("a refused run must leave no run=true in GITHUB_OUTPUT: %s", out)
	}
	calls, err := os.ReadFile(curlLog)
	if err != nil {
		t.Fatalf("the refusal must have been posted to the PR: %v", err)
	}
	if !strings.Contains(string(calls), "repos/o/r/issues/7/comments") {
		t.Fatalf("the PR reply must target the refused PR's issue comments:\n%s", calls)
	}
	if !strings.Contains(string(calls), "api.example.invalid") {
		t.Fatalf("the reply must use the ambient API URL:\n%s", calls)
	}
	// The comment body travels as the -d payload argument; the refusal text
	// must appear verbatim there.
	if !strings.Contains(string(calls), refusal) {
		t.Fatalf("the PR reply body must carry the refusal verbatim:\nwant: %s\ngot:  %s", refusal, calls)
	}
}

// TestClassifierRefusalPostingIsBestEffort pins that a posting failure
// never softens the refusal: the job still fails and the reason still
// reaches the job log.
func TestClassifierRefusalPostingIsBestEffort(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	curlScript := "#!/bin/sh\nexit 1\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(curlScript), 0o700); err != nil {
		t.Fatal(err)
	}
	eventPath := filepath.Join(dir, "event.json")
	event := `{"action":"created","issue":{"number":7,"pull_request":{}},"comment":{"body":"/reeve preview --force","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`
	if err := os.WriteFile(eventPath, []byte(event), 0o600); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(dir, "output")

	script := repoPath(t, ".github", "scripts", "classify-event.sh")
	// #nosec G204 -- the executable is a repository-owned script and the fixture travels through environment variables.
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(),
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"REEVE_REFUSAL_TOKEN=fake-token",
		"GITHUB_REPOSITORY=o/r",
		"GITHUB_EVENT_NAME=issue_comment",
		"GITHUB_EVENT_PATH="+eventPath,
		"GITHUB_OUTPUT="+outputPath,
		"REEVE_ALLOWED_ASSOCIATIONS=OWNER,MEMBER,COLLABORATOR",
		"REEVE_COMMAND_PREFIXES=/reeve",
	)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("the refused command must still fail the job when the reply cannot be posted")
	}
	if !strings.Contains(string(output), "/reeve preview refused: unknown argument `--force`") {
		t.Fatalf("the refusal must still reach the job log:\n%s", output)
	}
	if !strings.Contains(string(output), "warning: could not post the refusal reply on PR #7") {
		t.Fatalf("the posting failure must be stated:\n%s", output)
	}
}

// TestClassifierRefusesExplainExtraSelector: `explain a b` is a refusal
// (red job, posted reply), not a quiet skip - a malformed command must
// never dispatch as something else.
func TestClassifierRefusesExplainExtraSelector(t *testing.T) {
	event := `{"action":"created","issue":{"pull_request":{}},"comment":{"body":"/reeve explain one two","author_association":"OWNER","user":{"type":"User","login":"operator"}}}`
	out := classifyActionEventExpectRefusal(t, "issue_comment", event, "", "false")
	const want = "/reeve explain refused: unknown argument `two`. Accepted: <project/stack> (at most one). Nothing ran."
	if !strings.Contains(out, want) {
		t.Fatalf("the extra selector must be refused with the accepted form:\nwant: %s\ngot:  %s", want, out)
	}
}

// TestActionDeclaresDefaultTokenAuthor pins the default-token check. The
// expression runs in GitHub's evaluator, so the test pins its exact text and
// where it sits: the Run reeve step is the only one that sets
// REEVE_TOKEN_IS_DEFAULT, and it compares github-token with github.token.
func TestActionDeclaresDefaultTokenAuthor(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "actions", "reeve", "action.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	const want = "REEVE_TOKEN_IS_DEFAULT: ${{ inputs.github-token == format('{0}', github.token) && 'true' || 'false' }}"
	if strings.Count(text, "REEVE_TOKEN_IS_DEFAULT:") != 1 {
		t.Fatalf("REEVE_TOKEN_IS_DEFAULT must be set exactly once in the action")
	}
	if !strings.Contains(text, want) {
		t.Fatalf("the default-token check changed; want:\n%s", want)
	}
	step := text[strings.Index(text, "- name: Run reeve"):]
	if next := strings.Index(step[1:], "\n    - name:"); next >= 0 {
		step = step[:next+1]
	}
	if !strings.Contains(step, want) {
		t.Fatal("REEVE_TOKEN_IS_DEFAULT must be set on the Run reeve step, where the client reads it")
	}
	if !strings.Contains(text, "default: ${{ github.token }}") {
		t.Fatal("github-token must default to github.token, or the equality no longer identifies the default token")
	}
}
