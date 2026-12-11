package main

import (
	"strings"
	"testing"
)

// releaseJobBlock returns the text of one top-level job in release.yml, from
// its "  <name>:" line to the next top-level job.
func releaseJobBlock(t *testing.T, data, name string) string {
	t.Helper()
	start := strings.Index(data, "\n  "+name+":\n")
	if start < 0 {
		t.Fatalf("release.yml has no %s job", name)
	}
	start++
	rest := data[start+len("  "+name+":\n"):]
	end := len(rest)
	for _, line := range strings.SplitAfter(rest, "\n") {
		if len(line) > 2 && line[:2] == "  " && line[2] != ' ' && line[2] != '#' && strings.HasSuffix(strings.TrimSpace(line), ":") {
			end = strings.Index(rest, line)
			break
		}
	}
	return data[start : start+len("  "+name+":\n")+end]
}

// TestReleaseGatesMasterDispatchOnly pins the release trust boundary: a
// workflow_dispatch release on a ref that is neither master nor a version tag
// must be refused before the check suite, the tap token, tags, or GoReleaser
// run. A dispatch on a version tag ref is the release run the tag job starts,
// so it must pass. Tag pushes are the other initiation path.
func TestReleaseGatesMasterDispatchOnly(t *testing.T) {
	data := readRepoFile(t, ".github", "workflows", "release.yml")
	check := releaseJobBlock(t, data, "check")

	refusal := strings.Index(check, "- name: Refuse non-master dispatch")
	if refusal < 0 {
		t.Fatal("the check job must refuse a dispatch on an unsupported ref")
	}
	cond := "github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/master' && !startsWith(github.ref, 'refs/tags/v')"
	if !strings.Contains(check, cond) {
		t.Fatalf("the refusal must trigger only for a dispatch on neither master nor a version tag, want %q", cond)
	}
	if !strings.Contains(check, "::error::workflow_dispatch releases require the master ref or a version tag ref") {
		t.Fatal("the refusal must say what was refused and what to do instead")
	}
	if run := strings.Index(check, "run: mise run check"); run < 0 || refusal > run {
		t.Fatalf("the refusal (%d) must run before the check suite (%d)", refusal, run)
	}
	// Nothing meaningful may run before the refusal: the first real work is
	// the tap-token mint in the release job, which comes after the check job.
	if strings.Index(data, "- name: Refuse non-master dispatch") > strings.Index(data, "- name: Mint tap token") {
		t.Fatal("the refusal must run before any token minting")
	}
}

// TestReleaseRunsRepositoryChecks pins the release-evidence gate: the
// repository's check suite runs in a dedicated minimal-permission job that
// both the tag job and the release job need. A red check never pushes a
// version tag, mints the tap token, or touches id-token signing. The mise
// action is commit-pinned like every other external action.
func TestReleaseRunsRepositoryChecks(t *testing.T) {
	data := readRepoFile(t, ".github", "workflows", "release.yml")
	check := releaseJobBlock(t, data, "check")

	for _, want := range []string{
		"run: mise run check",
		"permissions:\n      contents: read",
		"uses: jdx/mise-action@b44d12e7d0d8ee7461bb893e1b1993500433185b",
	} {
		if !strings.Contains(check, want) {
			t.Fatalf("check job missing %q:\n%s", want, check)
		}
	}
	for _, banned := range []string{"write", "Mint tap token", "gh workflow run", "git push"} {
		if strings.Contains(check, banned) {
			t.Fatalf("minimal-permission check job must not contain %q:\n%s", banned, check)
		}
	}
	// Every job that pushes a tag or signs must wait for the check job.
	for _, job := range []string{"tag", "release"} {
		if !strings.Contains(releaseJobBlock(t, data, job), "\n    needs: check\n") {
			t.Fatalf("the %s job must declare needs: check", job)
		}
	}
	// The check job precedes the jobs it gates.
	checkIdx := strings.Index(data, "\n  check:\n")
	for _, job := range []string{"tag", "release"} {
		if idx := strings.Index(data, "\n  "+job+":\n"); idx < checkIdx {
			t.Fatalf("the check job (%d) must precede the %s job (%d)", checkIdx, job, idx)
		}
	}
}

// TestReleaseTagMustBeOnMaster pins the ref gate for every tag run: a
// hand-pushed tag and a dispatch on a tag ref both release only a commit
// that is already on master.
func TestReleaseTagMustBeOnMaster(t *testing.T) {
	data := readRepoFile(t, ".github", "workflows", "release.yml")
	check := releaseJobBlock(t, data, "check")

	step := strings.Index(check, "- name: Refuse a tag outside master")
	if step < 0 {
		t.Fatal("the check job must refuse a tag whose commit is not on master")
	}
	rest := check[step:]
	for _, want := range []string{
		"if: ${{ startsWith(github.ref, 'refs/tags/') }}",
		`git merge-base --is-ancestor "$GITHUB_SHA" origin/master`,
		"which is not on master",
	} {
		if !strings.Contains(rest, want) {
			t.Fatalf("tag-on-master step missing %q:\n%s", want, rest)
		}
	}
	if run := strings.Index(check, "run: mise run check"); step > run {
		t.Fatal("the tag-on-master refusal must run before the check suite")
	}
}
