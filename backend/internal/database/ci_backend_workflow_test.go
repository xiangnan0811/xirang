package database

import (
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type backendCIStep struct {
	name, id string
}

type backendCIJob struct {
	id, name string
	steps    []backendCIStep
}

var backendCIJobs = []backendCIJob{
	{"backend-full", "Backend Full Test & Build", []backendCIStep{
		{"Checkout", "checkout"}, {"Setup Go", "setup"}, {"Install recovery integration tools", "tools"},
		{"Verify local lint toolchain launcher", "launcher"}, {"Lint backend", "lint"}, {"Download modules", "modules"},
		{"Run backend tests", "tests"}, {"Check backend coverage", "coverage"}, {"Build backend", "build"},
		{"Install govulncheck", "install_vuln"}, {"Check Go vulnerabilities", "vuln"},
	}},
	{"backend-race", "Backend Race", []backendCIStep{
		{"Checkout", "checkout"}, {"Setup Go", "setup"}, {"Install recovery integration tools", "tools"},
		{"Download modules", "modules"}, {"Race concurrency-sensitive backend packages", "race"},
	}},
	{"backend-backupasset", "Backend Backup Asset", []backendCIStep{
		{"Checkout", "checkout"}, {"Setup Go", "setup"}, {"Install recovery integration tools", "tools"},
		{"Download modules", "modules"}, {"Backup-asset coverage floor", "coverage"}, {"Backup-asset load contract", "load"},
	}},
}

func validateBackendCIJobs(workflow ciWorkflow) error {
	for _, spec := range backendCIJobs {
		job, ok := workflow.Jobs[spec.id]
		if !ok || job.Name != spec.name || job.If != requiredPostgresSourceGate || !slices.Equal(job.Needs, []string{"classify"}) || job.Defaults.Run.WorkingDirectory != "backend" || len(job.Steps) != len(spec.steps) {
			return fmt.Errorf("invalid backend job %s", spec.id)
		}
		checks := make([]string, 0, len(spec.steps))
		for i, expected := range spec.steps {
			step := job.Steps[i]
			if step.Name != expected.name || step.ID != expected.id || step.If != "" || step.ContinueOnError != "" {
				return fmt.Errorf("invalid %s step %d", spec.id, i)
			}
			checks = append(checks, "steps."+expected.id+".outcome == 'success'")
		}
		proof := "${{ " + strings.Join(checks, " && ") + " && format('{0}/{1}/{2}/{3}/" + spec.id + "', github.repository, github.run_id, github.run_attempt, github.sha) || '' }}"
		if !maps.Equal(job.Outputs, map[string]string{"proof": proof}) {
			return fmt.Errorf("invalid proof for %s", spec.id)
		}
		checkout, setup, tools := job.Steps[0], job.Steps[1], job.Steps[2]
		if !checkoutFullSHAReference.MatchString(checkout.Uses) || !maps.Equal(checkout.With, map[string]string{"ref": "${{ github.sha }}"}) ||
			setup.Uses != "actions/setup-go@924ae3a1cded613372ab5595356fb5720e22ba16" ||
			!maps.Equal(setup.With, map[string]string{"go-version-file": "backend/go.mod", "cache": "true", "cache-dependency-path": "backend/go.sum"}) ||
			tools.Run != "sudo apt-get update && sudo apt-get install -y rsync openssh-server" {
			return fmt.Errorf("invalid setup for %s", spec.id)
		}
	}
	return validateBackendCICommands(workflow)
}

func validateBackendCICommands(workflow ciWorkflow) error {
	full := workflow.Jobs["backend-full"].Steps
	race := workflow.Jobs["backend-race"].Steps
	backup := workflow.Jobs["backend-backupasset"].Steps
	if full[3].Run != "bash ../scripts/lint-backend.test.sh" ||
		full[4].Uses != "golangci/golangci-lint-action@ba0d7d2ec06a0ea1cb5fa41b2e4a3ab91d21278a" ||
		!maps.Equal(full[4].With, map[string]string{"version": "v2.14.0", "install-mode": "goinstall", "working-directory": "backend", "only-new-issues": "false"}) ||
		full[5].Run != "go mod download" || race[3].Run != "go mod download" || backup[3].Run != "go mod download" ||
		full[6].Run != `rm -f -- coverage.out
go test -count=1 -coverprofile=coverage.out ./...
test ! -L "$GITHUB_WORKSPACE/.tmp"
test ! -L "$GITHUB_WORKSPACE/.tmp/agent"
mkdir -p "$GITHUB_WORKSPACE/.tmp/agent"
PROOF_WORK="$(mktemp -d "$GITHUB_WORKSPACE/.tmp/agent/ci-evidence.XXXXXXXX")"
trap 'rm -rf -- "$PROOF_WORK"' EXIT
TMPDIR="$PROOF_WORK" go build -o "$PROOF_WORK/verify-ci-profile" ./cmd/verify-ci-profile
TMPDIR="$PROOF_WORK" python3 -B ../scripts/ci-evidence.test.py --profile-verifier "$PROOF_WORK/verify-ci-profile"
` ||
		full[7].Run != `COV=$(go tool cover -func=coverage.out | awk '/^total:/ {print $3}' | sed 's/%//')
if [ -z "${COV}" ]; then
  echo "::error::Backend coverage report has no total percentage"
  exit 1
fi
echo "Backend coverage: ${COV}%"
if ! awk -v coverage="${COV}" 'BEGIN { exit !(coverage >= 60) }'; then
  echo "::error::Backend coverage ${COV}% is below the enforced 60% threshold"
  exit 1
fi
` || full[8].Run != "go build ./..." ||
		full[9].Run != "go install golang.org/x/vuln/cmd/govulncheck@v1.7.0" || full[10].Run != "govulncheck ./..." ||
		race[4].Run != "go test -race -timeout=20m ./internal/sshutil ./internal/backupasset/... ./internal/api/handlers/ ./internal/task ./internal/task/executor ./internal/task/verifier ./internal/ws ./internal/auth ./internal/bootstrap ./internal/policy ./internal/automation ./internal/alerting ./internal/escalation -count=1" ||
		backup[4].Run != "bash ../scripts/check-backupasset-coverage.sh" || backup[5].WorkingDirectory != "." ||
		backup[5].Run != "BACKUP_ASSET_LOAD_LOCAL=ci-bounded bash scripts/test-backup-asset-load.sh" {
		return fmt.Errorf("backend business commands changed")
	}
	return nil
}

func TestBackendCIJobsRejectBypasses(t *testing.T) {
	base := loadCIWorkflow(t)
	if err := validateBackendCIJobs(base); err != nil {
		t.Fatal(err)
	}
	for _, spec := range backendCIJobs {
		for _, tc := range []struct {
			name string
			edit func(*ciWorkflowJob)
		}{
			{"skip-job", func(j *ciWorkflowJob) { j.If = "false" }},
			{"classifier-fallback-lost", func(j *ciWorkflowJob) { j.If = "${{ needs.classify.outputs.mode != 'metadata' }}" }},
			{"missing-dependency", func(j *ciWorkflowJob) { j.Needs = nil }},
			{"missing-checkout", func(j *ciWorkflowJob) { j.Steps = j.Steps[1:] }},
			{"skipped-step", func(j *ciWorkflowJob) { j.Steps[len(j.Steps)-1].If = "false" }},
			{"ignored-failure", func(j *ciWorkflowJob) { j.Steps[len(j.Steps)-1].ContinueOnError = "true" }},
			{"missing-step-proof", func(j *ciWorkflowJob) { j.Outputs["proof"] = "${{ github.sha }}" }},
			{"cross-attempt-proof", func(j *ciWorkflowJob) {
				j.Outputs["proof"] = strings.ReplaceAll(j.Outputs["proof"], "github.run_attempt", "1")
			}},
			{"wrong-checkout", func(j *ciWorkflowJob) { j.Steps[0].With["ref"] = "main" }},
		} {
			t.Run(spec.id+"/"+tc.name, func(t *testing.T) {
				workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
				job := workflow.Jobs[spec.id]
				job.Steps = slices.Clone(job.Steps)
				job.Steps[0].With = maps.Clone(job.Steps[0].With)
				job.Outputs = maps.Clone(job.Outputs)
				tc.edit(&job)
				workflow.Jobs[spec.id] = job
				if err := validateBackendCIJobs(workflow); err == nil {
					t.Fatal("invalid backend job accepted")
				}
			})
		}
	}
	for _, tc := range []struct {
		name, job string
		index     int
		edit      func(*ciWorkflowStep)
	}{
		{"coverage-floor", "backend-full", 7, func(s *ciWorkflowStep) { s.Run = strings.Replace(s.Run, "coverage >= 60", "coverage >= 59", 1) }},
		{"test-failure-ignored", "backend-full", 6, func(s *ciWorkflowStep) {
			s.Run = strings.Replace(s.Run, "go test -count=1 -coverprofile=coverage.out ./...", "go test -count=1 -coverprofile=coverage.out ./... || true", 1)
		}},
		{"race-selector", "backend-race", 4, func(s *ciWorkflowStep) { s.Run = strings.Replace(s.Run, " ./internal/escalation", "", 1) }},
		{"backup-load", "backend-backupasset", 5, func(s *ciWorkflowStep) { s.Run = "true" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
			job := workflow.Jobs[tc.job]
			job.Steps = slices.Clone(job.Steps)
			tc.edit(&job.Steps[tc.index])
			workflow.Jobs[tc.job] = job
			if err := validateBackendCIJobs(workflow); err == nil {
				t.Fatal("invalid backend command accepted")
			}
		})
	}
}

func TestBackendCIAggregateRejectsInvalidProof(t *testing.T) {
	workflow := loadCIWorkflow(t)
	if err := validateProtectedSourceWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	job := workflow.Jobs["backend"]
	index := slices.IndexFunc(job.Steps, func(s ciWorkflowStep) bool { return s.Name == "Require successful backend jobs" })
	guard := job.Steps[index]
	wantEnv := map[string]string{
		"CLASSIFY_RESULT": "${{ needs.classify.result }}", "FULL_RESULT": "${{ needs.backend-full.result }}",
		"RACE_RESULT": "${{ needs.backend-race.result }}", "BACKUP_RESULT": "${{ needs.backend-backupasset.result }}",
		"FULL_PROOF": "${{ needs.backend-full.outputs.proof }}", "RACE_PROOF": "${{ needs.backend-race.outputs.proof }}",
		"BACKUP_PROOF": "${{ needs.backend-backupasset.outputs.proof }}",
	}
	if guard.If != protectedAlwaysStepGate || guard.ContinueOnError != "" || guard.WorkingDirectory != "." || !maps.Equal(guard.Env, wantEnv) {
		t.Fatal("aggregate does not consume all required results and proofs")
	}
	identity := "owner/repo/123/2/abc123"
	valid := map[string]string{
		"GITHUB_REPOSITORY": "owner/repo", "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "2", "GITHUB_SHA": "abc123",
		"CLASSIFY_RESULT": "success", "FULL_RESULT": "success", "RACE_RESULT": "success", "BACKUP_RESULT": "success",
		"FULL_PROOF": identity + "/backend-full", "RACE_PROOF": identity + "/backend-race", "BACKUP_PROOF": identity + "/backend-backupasset",
	}
	run := func(values map[string]string) ([]byte, error) {
		cmd := exec.Command("bash", "-c", guard.Run) //nolint:gosec // The script is the checked-in workflow step.
		cmd.Dir = filepath.Join(t.TempDir(), guard.WorkingDirectory)
		for key, value := range values {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		return cmd.CombinedOutput()
	}
	if output, err := run(valid); err != nil {
		t.Fatalf("valid proofs rejected: %v: %s", err, output)
	}
	for _, key := range []string{"CLASSIFY_RESULT", "FULL_RESULT", "RACE_RESULT", "BACKUP_RESULT"} {
		for _, value := range []string{"failure", "cancelled", "skipped", ""} {
			t.Run(key+"/"+value, func(t *testing.T) {
				values := maps.Clone(valid)
				values[key] = value
				if output, err := run(values); err == nil || !strings.Contains(string(output), "Re-run all jobs") {
					t.Fatalf("invalid result accepted: %v: %s", err, output)
				}
			})
		}
	}
	for _, key := range []string{"FULL_PROOF", "RACE_PROOF", "BACKUP_PROOF"} {
		for name, value := range map[string]string{
			"missing": "", "wrong-repository": "other/repo/123/2/abc123", "wrong-run": "owner/repo/124/2/abc123",
			"wrong-attempt": "owner/repo/123/1/abc123", "wrong-sha": "owner/repo/123/2/other", "wrong-job": identity + "/other",
		} {
			t.Run(key+"/"+name, func(t *testing.T) {
				values := maps.Clone(valid)
				if name != "missing" && name != "wrong-job" {
					value += strings.TrimPrefix(valid[key], identity)
				}
				values[key] = value
				if output, err := run(values); err == nil {
					t.Fatalf("invalid proof accepted: %s", output)
				}
			})
		}
	}
}
