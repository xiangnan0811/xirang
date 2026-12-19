package database

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"xirang/backend/internal/requiredpostgres"

	"gopkg.in/yaml.v3"
)

type ciWorkflow struct {
	Jobs map[string]ciWorkflowJob `yaml:"jobs"`
}

type ciWorkflowJob struct {
	Name           string             `yaml:"name"`
	Needs          []string           `yaml:"needs"`
	Defaults       ciWorkflowDefaults `yaml:"defaults"`
	If             string             `yaml:"if"`
	Env            map[string]string  `yaml:"env"`
	Permissions    map[string]string  `yaml:"permissions"`
	Outputs        map[string]string  `yaml:"outputs"`
	TimeoutMinutes int                `yaml:"timeout-minutes"`
	Services       map[string]struct {
		Image string `yaml:"image"`
	} `yaml:"services"`
	Steps []ciWorkflowStep `yaml:"steps"`
}

type ciWorkflowDefaults struct {
	Run ciWorkflowRunDefaults `yaml:"run"`
}

type ciWorkflowRunDefaults struct {
	WorkingDirectory string `yaml:"working-directory"`
}

type ciWorkflowStep struct {
	ID               string            `yaml:"id"`
	Name             string            `yaml:"name"`
	ContinueOnError  string            `yaml:"continue-on-error"`
	Run              string            `yaml:"run"`
	WorkingDirectory string            `yaml:"working-directory"`
	If               string            `yaml:"if"`
	Uses             string            `yaml:"uses"`
	With             map[string]string `yaml:"with"`
	Env              map[string]string `yaml:"env"`
}

func loadCIWorkflow(t *testing.T) ciWorkflow {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read CI workflow: %v", err)
	}
	var workflow ciWorkflow
	if err := yaml.Unmarshal(contents, &workflow); err != nil {
		t.Fatalf("parse CI workflow YAML: %v", err)
	}
	return workflow
}

func TestCICompleteWorkflow(t *testing.T) {
	workflow := loadCIWorkflow(t)
	job, ok := workflow.Jobs["ci-complete"]
	if !ok || job.Name != "CI Complete" || job.If != "${{ always() }}" {
		t.Fatal("missing or incorrectly gated CI Complete job")
	}
	dependencies := make(map[string]bool, len(job.Needs))
	for _, need := range job.Needs {
		if need == "ci-complete" || dependencies[need] {
			t.Fatalf("invalid CI Complete dependency %q", need)
		}
		dependencies[need] = true
	}
	if len(dependencies) != len(workflow.Jobs)-1 {
		t.Fatal("CI Complete must directly depend on every other job")
	}
	for id := range workflow.Jobs {
		if id != "ci-complete" && !dependencies[id] {
			t.Fatalf("CI Complete missing dependency %q", id)
		}
	}
	if !maps.Equal(job.Permissions, map[string]string{"contents": "read", "actions": "read"}) || len(job.Steps) != 3 {
		t.Fatal("invalid CI Complete permissions or steps")
	}
	checkout, verify, cancel := job.Steps[0], job.Steps[1], job.Steps[2]
	if checkout.Name != "Checkout" || !checkoutFullSHAReference.MatchString(checkout.Uses) || checkout.If != "" ||
		!maps.Equal(checkout.With, map[string]string{
			"ref": "${{ github.sha }}", "fetch-depth": "2", "persist-credentials": "false",
			"sparse-checkout-cone-mode": "false", "sparse-checkout": ".github/workflows/ci.yml\nscripts/classify-ci-event.py\nscripts/ci_attempt.py\nscripts/ci-complete.py\n",
		}) {
		t.Fatal("invalid CI Complete checkout")
	}
	if verify.Name != "Verify CI completion" || verify.Run != "python3 scripts/ci-complete.py" || verify.If != "" ||
		!maps.Equal(verify.Env, map[string]string{"GH_TOKEN": "${{ github.token }}", "CI_WORKFLOW_SHA": "${{ github.workflow_sha }}", "CI_NEEDS": "${{ toJSON(needs) }}"}) {
		t.Fatal("invalid CI Complete verifier")
	}
	if cancel.Name != "Reject cancelled CI gate" || cancel.If != "${{ cancelled() }}" || cancel.Run != "exit 1" {
		t.Fatal("invalid CI Complete cancellation guard")
	}
	frontend := workflow.Jobs["frontend"]
	step := slices.IndexFunc(frontend.Steps, func(step ciWorkflowStep) bool { return step.Name == "Test CI event classification" })
	if step < 0 || frontend.Steps[step].Run != "python3 ../scripts/classify-ci-event.test.py\npython3 ../scripts/ci-complete.test.py\n" {
		t.Fatal("CI gate regression tests must run with classifier tests")
	}
}

func TestBackendCIRaceGateIncludesConcurrentStatePackages(t *testing.T) {
	workflow := loadCIWorkflow(t)
	if err := validateProtectedSourceWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	base := workflow
	for _, protected := range []struct{ id, name string }{
		{"backend", "Backend Test & Build"},
		{"frontend", "Frontend Test & Build"},
		{"doc-freshness", "Doc Freshness Check"},
	} {
		t.Run(protected.id, func(t *testing.T) {
			checkout := slices.IndexFunc(base.Jobs[protected.id].Steps, func(step ciWorkflowStep) bool {
				return strings.HasPrefix(step.Uses, "actions/checkout@")
			})
			if checkout < 0 {
				t.Fatal("base workflow has no checkout")
			}
			ordinary := slices.IndexFunc(base.Jobs[protected.id].Steps, func(step ciWorkflowStep) bool {
				return step.If == protectedStepGate
			})
			if ordinary < 0 {
				t.Fatal("base workflow has no ordinary source step")
			}
			metadataCheckout := slices.IndexFunc(base.Jobs[protected.id].Steps, func(step ciWorkflowStep) bool { return step.Name == "Checkout metadata verifier" })
			verifier := slices.IndexFunc(base.Jobs[protected.id].Steps, func(step ciWorkflowStep) bool { return step.Name == "Verify source check" })
			if metadataCheckout < 0 || verifier < 0 {
				t.Fatal("metadata verifier steps missing")
			}
			t.Run("alternative-full-sha-checkouts", func(t *testing.T) {
				workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
				job := workflow.Jobs[protected.id]
				job.Steps = slices.Clone(job.Steps)
				job.Steps[checkout].Uses = "actions/checkout@" + strings.Repeat("a", 40)
				job.Steps[metadataCheckout].Uses = "actions/checkout@" + strings.Repeat("b", 40)
				workflow.Jobs[protected.id] = job
				if err := validateProtectedSourceWorkflow(workflow); err != nil {
					t.Fatalf("alternative full-SHA checkout references rejected: %v", err)
				}
			})
			tests := []struct {
				name   string
				mutate func(*ciWorkflowJob)
			}{
				{"job-if-missing", func(job *ciWorkflowJob) { job.If = "" }},
				{"job-if-false", func(job *ciWorkflowJob) { job.If = "false" }},
				{"old-source-only-gate", func(job *ciWorkflowJob) { job.If = requiredPostgresSourceGate }},
				{"missing-classify", func(job *ciWorkflowJob) { job.Needs = nil }},
				{"extra-need", func(job *ciWorkflowJob) { job.Needs = []string{"classify", "other"} }},
				{"wrong-source-name", func(job *ciWorkflowJob) { job.Name = "wrong" }},
				{"mode-only-name", func(job *ciWorkflowJob) {
					job.Name = "${{ needs.classify.outputs.mode == 'metadata' && 'Metadata only / " + protected.name + "' || '" + protected.name + "' }}"
				}},
				{"empty-steps", func(job *ciWorkflowJob) { job.Steps = nil }},
				{"step-if-missing", func(job *ciWorkflowJob) { job.Steps[ordinary].If = "" }},
				{"step-if-false", func(job *ciWorkflowJob) { job.Steps[ordinary].If = "false" }},
				{"step-mode-only", func(job *ciWorkflowJob) { job.Steps[ordinary].If = "${{ needs.classify.outputs.mode != 'metadata' }}" }},
				{"step-reversed", func(job *ciWorkflowJob) {
					job.Steps[ordinary].If = "${{ needs.classify.result == 'success' && needs.classify.outputs.mode == 'metadata' }}"
				}},
				{"step-unconditional-always", func(job *ciWorkflowJob) { job.Steps[ordinary].If = "${{ always() }}" }},
				{"step-extra-always", func(job *ciWorkflowJob) { job.Steps[ordinary].If = protectedAlwaysStepGate }},
				{"checkout-head-ref", func(job *ciWorkflowJob) {
					job.Steps[checkout].With["ref"] = "${{ github.event.pull_request.head.sha }}"
				}},
				{"checkout-moving-ref", func(job *ciWorkflowJob) { job.Steps[checkout].With["ref"] = "main" }},
				{"checkout-wrong-pin", func(job *ciWorkflowJob) { job.Steps[checkout].Uses = "actions/checkout@main" }},
				{"checkout-version-tag", func(job *ciWorkflowJob) { job.Steps[checkout].Uses = "actions/checkout@v4" }},
				{"checkout-short-sha", func(job *ciWorkflowJob) { job.Steps[checkout].Uses = "actions/checkout@" + strings.Repeat("a", 39) }},
				{"checkout-nonhex-sha", func(job *ciWorkflowJob) {
					job.Steps[checkout].Uses = "actions/checkout@" + strings.Repeat("a", 39) + "g"
				}},
				{"checkout-overlong-sha", func(job *ciWorkflowJob) { job.Steps[checkout].Uses = "actions/checkout@" + strings.Repeat("a", 41) }},
				{"checkout-missing", func(job *ciWorkflowJob) { job.Steps[checkout].Uses = "" }},
				{"checkout-duplicate", func(job *ciWorkflowJob) { job.Steps = append(job.Steps, job.Steps[checkout]) }},
				{"source-sparse", func(job *ciWorkflowJob) { job.Steps[checkout].With["sparse-checkout"] = "scripts" }},
				{"timeout-missing", func(job *ciWorkflowJob) { job.TimeoutMinutes = 0 }},
				{"write-permission", func(job *ciWorkflowJob) { job.Permissions["checks"] = "write" }},
				{"missing-permission", func(job *ciWorkflowJob) { delete(job.Permissions, "actions") }},
				{"missing-verifier", func(job *ciWorkflowJob) { job.Steps = slices.Delete(job.Steps, verifier, verifier+1) }},
				{"duplicate-verifier", func(job *ciWorkflowJob) { job.Steps = append(job.Steps, job.Steps[verifier]) }},
				{"verifier-gate", func(job *ciWorkflowJob) { job.Steps[verifier].If = protectedStepGate }},
				{"verifier-mode-only", func(job *ciWorkflowJob) { job.Steps[verifier].If = "${{ needs.classify.outputs.mode == 'metadata' }}" }},
				{"metadata-checkout-mode-only", func(job *ciWorkflowJob) {
					job.Steps[metadataCheckout].If = "${{ needs.classify.outputs.mode == 'metadata' }}"
				}},
				{"verifier-directory", func(job *ciWorkflowJob) { job.Steps[verifier].WorkingDirectory = "." }},
				{"verifier-record", func(job *ciWorkflowJob) { delete(job.Steps[verifier].Env, "CI_METADATA_RECORD") }},
				{"verifier-token", func(job *ciWorkflowJob) { delete(job.Steps[verifier].Env, "GH_TOKEN") }},
				{"verifier-command", func(job *ciWorkflowJob) { job.Steps[verifier].Run = "true" }},
				{"metadata-ref", func(job *ciWorkflowJob) { job.Steps[metadataCheckout].With["ref"] = "main" }},
				{"metadata-pin", func(job *ciWorkflowJob) { job.Steps[metadataCheckout].Uses = "actions/checkout@main" }},
				{"metadata-version-tag", func(job *ciWorkflowJob) { job.Steps[metadataCheckout].Uses = "actions/checkout@v4" }},
				{"metadata-short-sha", func(job *ciWorkflowJob) {
					job.Steps[metadataCheckout].Uses = "actions/checkout@" + strings.Repeat("a", 39)
				}},
				{"metadata-nonhex-sha", func(job *ciWorkflowJob) {
					job.Steps[metadataCheckout].Uses = "actions/checkout@" + strings.Repeat("a", 39) + "g"
				}},
				{"metadata-overlong-sha", func(job *ciWorkflowJob) {
					job.Steps[metadataCheckout].Uses = "actions/checkout@" + strings.Repeat("a", 41)
				}},
				{"metadata-sparse", func(job *ciWorkflowJob) { delete(job.Steps[metadataCheckout].With, "sparse-checkout") }},
				{"metadata-missing-attempt-helper", func(job *ciWorkflowJob) {
					job.Steps[metadataCheckout].With["sparse-checkout"] = "scripts/classify-ci-event.py\n"
				}},
				{"metadata-checkout-missing", func(job *ciWorkflowJob) { job.Steps = slices.Delete(job.Steps, metadataCheckout, metadataCheckout+1) }},
				{"metadata-checkout-duplicate", func(job *ciWorkflowJob) { job.Steps = append(job.Steps, job.Steps[metadataCheckout]) }},
			}
			if protected.id == "doc-freshness" {
				tests = append(tests, struct {
					name   string
					mutate func(*ciWorkflowJob)
				}{"checkout-shallow", func(job *ciWorkflowJob) { delete(job.Steps[checkout].With, "fetch-depth") }})
			}
			if protected.id == "backend" {
				for _, stepName := range []string{"Require successful backend jobs", "Reject cancelled backend gate"} {
					stepIndex := slices.IndexFunc(base.Jobs[protected.id].Steps, func(step ciWorkflowStep) bool { return step.Name == stepName })
					if stepIndex < 0 {
						t.Fatalf("backend step %q missing from base", stepName)
					}
					tests = append(tests, struct {
						name   string
						mutate func(*ciWorkflowJob)
					}{stepName + "/missing-step", func(job *ciWorkflowJob) {
						job.Steps = slices.Delete(job.Steps, stepIndex, stepIndex+1)
					}})
					tests = append(tests, struct {
						name   string
						mutate func(*ciWorkflowJob)
					}{stepName + "/wrong-gate", func(job *ciWorkflowJob) { job.Steps[stepIndex].If = "false" }})
				}
			}
			if protected.id == "frontend" {
				for _, stepName := range []string{"Upload browser execution evidence", "Check frontend coverage"} {
					stepIndex := slices.IndexFunc(base.Jobs[protected.id].Steps, func(step ciWorkflowStep) bool {
						return step.Name == stepName
					})
					if stepIndex < 0 {
						t.Fatalf("frontend step %q missing from base", stepName)
					}
					for _, mutation := range []struct {
						name   string
						mutate func(*ciWorkflowJob, int)
					}{
						{"missing-always", func(job *ciWorkflowJob, i int) { job.Steps[i].If = protectedStepGate }},
						{"missing-step", func(job *ciWorkflowJob, i int) { job.Steps = append(job.Steps[:i], job.Steps[i+1:]...) }},
						{"duplicate-step", func(job *ciWorkflowJob, i int) { job.Steps = append(job.Steps, job.Steps[i]) }},
					} {
						tests = append(tests, struct {
							name   string
							mutate func(*ciWorkflowJob)
						}{stepName + "/" + mutation.name, func(job *ciWorkflowJob) {
							mutation.mutate(job, stepIndex)
						}})
					}
				}
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
					job := workflow.Jobs[protected.id]
					job.Steps = slices.Clone(job.Steps)
					job.Permissions = maps.Clone(job.Permissions)
					for i := range job.Steps {
						job.Steps[i].With = maps.Clone(job.Steps[i].With)
						job.Steps[i].Env = maps.Clone(job.Steps[i].Env)
					}
					tc.mutate(&job)
					workflow.Jobs[protected.id] = job
					if err := validateProtectedSourceWorkflow(workflow); err == nil {
						t.Fatal("invalid protected source workflow accepted")
					}
				})
			}
			t.Run("missing-job", func(t *testing.T) {
				workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
				delete(workflow.Jobs, protected.id)
				if err := validateProtectedSourceWorkflow(workflow); err == nil {
					t.Fatal("missing protected job accepted")
				}
			})
		})
	}
	t.Run("missing-classify-record-output", func(t *testing.T) {
		changed := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
		job := changed.Jobs["classify"]
		job.Outputs = maps.Clone(job.Outputs)
		delete(job.Outputs, "record")
		changed.Jobs["classify"] = job
		if err := validateProtectedSourceWorkflow(changed); err == nil {
			t.Fatal("missing record output accepted")
		}
	})
	backendJob, ok := workflow.Jobs["backend-race"]
	if !ok {
		t.Fatal("CI workflow has no active backend race job")
	}

	requiredPackages := []string{
		"./internal/sshutil", "./internal/backupasset/...", "./internal/api/handlers/",
		"./internal/task", "./internal/task/executor", "./internal/task/verifier",
		"./internal/ws", "./internal/auth", "./internal/bootstrap", "./internal/policy",
		"./internal/automation", "./internal/alerting", "./internal/escalation",
	}
	var raceStep *ciWorkflowStep
	var raceArgs []string
	for index := range backendJob.Steps {
		step := &backendJob.Steps[index]
		args, ok := activeGoRaceTestArgs(step.Run)
		if !ok {
			continue
		}
		if raceStep != nil {
			t.Fatalf("backend job has multiple active go test -race steps: %q and %q", raceStep.Name, step.Name)
		}
		raceStep = step
		raceArgs = args
	}
	if raceStep == nil {
		t.Fatal("backend job has no active go test -race step")
	}

	workingDirectory := raceStep.WorkingDirectory
	if workingDirectory == "" {
		workingDirectory = backendJob.Defaults.Run.WorkingDirectory
	}
	if filepath.Clean(workingDirectory) != "backend" {
		t.Fatalf("backend race step working-directory=%q, want backend", workingDirectory)
	}

	packageSet := make(map[string]struct{})
	for _, arg := range raceArgs {
		if strings.HasPrefix(arg, "./") {
			packageSet[arg] = struct{}{}
		}
	}
	if len(packageSet) == 0 {
		t.Fatal("backend go test -race command has an empty package selection")
	}
	for _, packagePath := range requiredPackages {
		if _, ok := packageSet[packagePath]; !ok {
			t.Errorf("backend go test -race command omits %s", packagePath)
		}
	}
}

const protectedJobGate = "${{ !cancelled() }}"
const protectedStepGate = "${{ needs.classify.result != 'success' || needs.classify.outputs.mode != 'metadata' }}"
const protectedAlwaysStepGate = "${{ always() && (needs.classify.result != 'success' || needs.classify.outputs.mode != 'metadata') }}"
const metadataStepGate = "${{ needs.classify.result == 'success' && needs.classify.outputs.mode == 'metadata' }}"

var checkoutFullSHAReference = regexp.MustCompile(`^actions/checkout@[0-9a-f]{40}$`)

func validateProtectedSourceWorkflow(workflow ciWorkflow) error {
	classify, ok := workflow.Jobs["classify"]
	if !ok || classify.Outputs["record"] != "${{ steps.event.outputs.record }}" {
		return fmt.Errorf("missing classifier record output")
	}
	for _, protected := range []struct{ id, name string }{
		{"backend", "Backend Test & Build"},
		{"frontend", "Frontend Test & Build"},
		{"doc-freshness", "Doc Freshness Check"},
	} {
		job, ok := workflow.Jobs[protected.id]
		if !ok {
			return fmt.Errorf("%s job is missing", protected.id)
		}
		gate, needs := protectedJobGate, []string{"classify"}
		if protected.id == "backend" {
			gate, needs = "${{ always() }}", []string{"classify", "backend-full", "backend-race", "backend-backupasset"}
		}
		if job.If != gate || !slices.Equal(job.Needs, needs) || job.Name != protected.name {
			return fmt.Errorf("%s job has an invalid admission gate, dependency, or name", protected.id)
		}
		if job.TimeoutMinutes != 360 || !maps.Equal(job.Permissions, map[string]string{
			"contents": "read", "actions": "read", "pull-requests": "read", "checks": "read",
		}) {
			return fmt.Errorf("%s invalid timeout or permissions", protected.id)
		}
		if len(job.Steps) == 0 {
			return fmt.Errorf("%s job has no steps", protected.id)
		}
		checkouts := 0
		metadataCheckout, verifier, backendAggregate, cancellation := 0, 0, 0, 0
		alwaysSteps := map[string]int{"Upload browser execution evidence": 0, "Check frontend coverage": 0}
		for index, step := range job.Steps {
			if protected.id == "backend" && step.Name == "Reject cancelled backend gate" {
				cancellation++
				if step.If != "${{ cancelled() }}" || step.Run != "exit 1" || step.ContinueOnError != "" || step.WorkingDirectory != "." || index != len(job.Steps)-1 {
					return fmt.Errorf("backend invalid cancellation guard")
				}
				continue
			}
			if step.Name == "Checkout metadata verifier" {
				metadataCheckout++
				if step.If != metadataStepGate || !checkoutFullSHAReference.MatchString(step.Uses) ||
					!maps.Equal(step.With, map[string]string{
						"ref": "${{ github.sha }}", "fetch-depth": "2", "persist-credentials": "false",
						"sparse-checkout-cone-mode": "false", "sparse-checkout": "scripts/classify-ci-event.py\nscripts/ci_attempt.py\n",
					}) || step.Run != "" || step.WorkingDirectory != "" || len(step.Env) != 0 {
					return fmt.Errorf("%s invalid metadata checkout", protected.id)
				}
				if checkouts != 1 {
					return fmt.Errorf("%s metadata checkout position", protected.id)
				}
				continue
			}
			if step.Name == "Verify source check" {
				verifier++
				if step.If != metadataStepGate || step.WorkingDirectory != "${{ github.workspace }}" ||
					step.Uses != "" || len(step.With) != 0 ||
					step.Run != "python3 scripts/classify-ci-event.py --source-check '"+protected.name+"'" ||
					!maps.Equal(step.Env, map[string]string{
						"GH_TOKEN": "${{ github.token }}", "CI_WORKFLOW_SHA": "${{ github.workflow_sha }}",
						"CI_METADATA_RECORD": "${{ needs.classify.outputs.record }}",
					}) || index == 0 || job.Steps[index-1].Name != "Checkout metadata verifier" {
					return fmt.Errorf("%s invalid source verifier", protected.id)
				}
				continue
			}
			gate := protectedStepGate
			if protected.id == "backend" && step.Name == "Require successful backend jobs" {
				backendAggregate++
				gate = protectedAlwaysStepGate
			}
			if _, isAlways := alwaysSteps[step.Name]; protected.id == "frontend" && isAlways {
				alwaysSteps[step.Name]++
				gate = protectedAlwaysStepGate
			}
			if step.If != gate {
				return fmt.Errorf("%s step %d %q has invalid gate %q", protected.id, index, step.Name, step.If)
			}
			if strings.HasPrefix(step.Uses, "actions/checkout@") {
				checkouts++
				if !checkoutFullSHAReference.MatchString(step.Uses) || step.With["ref"] != "${{ github.sha }}" ||
					step.With["sparse-checkout"] != "" || step.With["sparse-checkout-cone-mode"] != "" ||
					(protected.id == "doc-freshness" && step.With["fetch-depth"] != "0") {
					return fmt.Errorf("%s step %d %q has invalid checkout pin, ref, or history", protected.id, index, step.Name)
				}
			}
		}
		if metadataCheckout != 1 || verifier != 1 {
			return fmt.Errorf("%s requires one metadata checkout and verifier", protected.id)
		}
		if checkouts != 1 {
			return fmt.Errorf("%s job requires one checkout, got %d", protected.id, checkouts)
		}
		if protected.id == "backend" && (backendAggregate != 1 || cancellation != 1) {
			return fmt.Errorf("backend requires one aggregate and one cancellation guard")
		}
		if protected.id == "frontend" {
			for name, count := range alwaysSteps {
				if count != 1 {
					return fmt.Errorf("%s job requires one %q step, got %d", protected.id, name, count)
				}
			}
		}
	}
	return nil
}

const requiredPostgresTestDSN = "postgres://postgres:FAKE_POSTGRES_PASSWORD_FOR_TEST_ONLY@127.0.0.1:5432/xirang_test?sslmode=disable"

const requiredPostgresRunnerCommand = `bash ../scripts/run-required-postgres-tests.sh --shard "${GITHUB_JOB##*-}" --evidence-dir "${{ runner.temp }}/required-postgres-evidence"`
const requiredPostgresMergeCommand = `bash ../scripts/run-required-postgres-tests.sh --merge-dir "${{ runner.temp }}/pg-shards" --evidence-dir "${{ runner.temp }}/required-postgres-evidence"`
const requiredPostgresSourceGate = "${{ !cancelled() && (needs.classify.result != 'success' || needs.classify.outputs.mode != 'metadata') }}"
const requiredPostgresAggregateGate = "${{ always() && (needs.classify.result != 'success' || needs.classify.outputs.mode != 'metadata') }}"
const requiredPostgresJobName = "${{ needs.classify.result == 'success' && needs.classify.outputs.mode == 'metadata' && 'Metadata only / PostgreSQL Migration Parity' || 'PostgreSQL Migration Parity' }}"
const requiredPostgresShardOne = "${{ github.job == 'postgres-shard-1' }}"
const requiredPostgresEvidencePath = "${{ runner.temp }}/required-postgres-evidence"
const requiredPostgresArtifactPrefix = "required-postgres-${{ github.run_id }}-${{ github.run_attempt }}-"

var requiredPostgresEnvironment = []string{
	"REQUIRE_POSTGRES_MIGRATION_TEST", "REQUIRE_POSTGRES_RECOVERY_TEST",
	"REQUIRE_POSTGRES_CATALOG_TEST", "REQUIRE_POSTGRES_SEARCH_TEST",
	"REQUIRE_POSTGRES_OVERLAY_TEST", "REQUIRE_POSTGRES_CONTENT_TEST",
	"REQUIRE_POSTGRES_PROCESSING_TEST", "REQUIRE_POSTGRES_EXPORT_TEST",
	"REQUIRE_POSTGRES_GENERAL_TEST", "REQUIRE_POSTGRES_TASK_TERMINAL_TEST",
	"REQUIRE_POSTGRES_ESCALATION_PREVIEW_TEST", "REQUIRE_POSTGRES_LEASE_TEST",
	"REQUIRE_POSTGRES_REPOSITORY_TEST", "REQUIRE_POSTGRES_PRODUCER_RETENTION_TEST",
}

func validateRequiredPostgresWorkflow(workflow ciWorkflow) error {
	identity := map[string]string{
		"GITHUB_REPOSITORY": "${{ github.repository }}", "GITHUB_RUN_ID": "${{ github.run_id }}",
		"GITHUB_RUN_ATTEMPT": "${{ github.run_attempt }}", "GITHUB_SHA": "${{ github.sha }}",
	}
	for shard := 1; shard <= 3; shard++ {
		id := fmt.Sprintf("postgres-shard-%d", shard)
		job, ok := workflow.Jobs[id]
		if !ok || job.Name != fmt.Sprintf("PostgreSQL Shard %d", shard) || job.If != requiredPostgresSourceGate ||
			!slices.Equal(job.Needs, []string{"classify"}) || job.Defaults.Run.WorkingDirectory != "backend" {
			return fmt.Errorf("%s has invalid name, dependency, gate or working directory", id)
		}
		if job.Env["TEST_POSTGRES_DSN"] != requiredPostgresTestDSN || job.Services["postgres"].Image == "" {
			return fmt.Errorf("%s has no PostgreSQL service or test DSN", id)
		}
		for key, value := range identity {
			if job.Env[key] != value {
				return fmt.Errorf("%s has invalid identity %s", id, key)
			}
		}
		for _, key := range requiredPostgresEnvironment {
			if job.Env[key] != "1" {
				return fmt.Errorf("%s does not enable %s", id, key)
			}
		}
		wantSteps := []string{"Checkout", "Identify PostgreSQL shard", "Setup Go", "Install recovery integration tools", "Download modules", "Test required PostgreSQL runner protocol", "Run required PostgreSQL inventory", "Upload required PostgreSQL shard evidence", "Run PostgreSQL backup and restore round-trip"}
		if len(job.Steps) != len(wantSteps) {
			return fmt.Errorf("%s invalid step count", id)
		}
		goTest := regexp.MustCompile(`\bgo[[:space:]]+test\b`)
		steps := make(map[string]ciWorkflowStep)
		for i, step := range job.Steps {
			if step.Name != wantSteps[i] {
				return fmt.Errorf("%s invalid step %d", id, i)
			}
			if _, exists := steps[step.Name]; exists {
				return fmt.Errorf("%s duplicate step %q", id, step.Name)
			}
			steps[step.Name] = step
			if goTest.MatchString(step.Run) || strings.Contains(step.Run, "cmd/required-postgres-tests") {
				return fmt.Errorf("%s has a direct Go test", id)
			}
			if strings.Contains(step.Run, "run-required-postgres-tests.sh") && step.Name != "Run required PostgreSQL inventory" {
				return fmt.Errorf("%s has an extra inventory runner", id)
			}
		}
		checkout := steps["Checkout"]
		if !checkoutFullSHAReference.MatchString(checkout.Uses) || checkout.With["ref"] != "${{ github.sha }}" || checkout.If != "" {
			return fmt.Errorf("%s invalid checkout", id)
		}
		for _, name := range []string{"Setup Go", "Install recovery integration tools", "Download modules"} {
			if steps[name].If != "" {
				return fmt.Errorf("%s has conditional %s", id, name)
			}
		}
		if !regexp.MustCompile(`^actions/setup-go@[0-9a-f]{40}$`).MatchString(steps["Setup Go"].Uses) {
			return fmt.Errorf("%s has unpinned Go setup", id)
		}
		identify := steps["Identify PostgreSQL shard"]
		if identify.ID != "shard" || identify.If != "" || !strings.Contains(identify.Run, `postgres-shard-[123]) echo "number=${GITHUB_JOB##*-}"`) ||
			!strings.Contains(identify.Run, "exit 1") {
			return fmt.Errorf("%s invalid shard identity", id)
		}
		runner := steps["Run required PostgreSQL inventory"]
		if runner.Run != requiredPostgresRunnerCommand || runner.If != "" || runner.WorkingDirectory != "" ||
			runner.Env["TEST_COMPOSED_POSTGRES_CONTAINER"] != "${{ job.services.postgres.id }}" {
			return fmt.Errorf("%s invalid inventory runner", id)
		}
		protocol := steps["Test required PostgreSQL runner protocol"]
		if protocol.If != requiredPostgresShardOne || protocol.Run != "bash ../scripts/run-required-postgres-tests.test.sh" {
			return fmt.Errorf("%s invalid protocol test", id)
		}
		backup := steps["Run PostgreSQL backup and restore round-trip"]
		if backup.If != requiredPostgresShardOne || backup.WorkingDirectory != "." ||
			backup.Env["POSTGRES_SERVICE_CONTAINER"] != "${{ job.services.postgres.id }}" ||
			!strings.Contains(backup.Run, "postgres-backup-restore.integration.test.sh") {
			return fmt.Errorf("%s invalid backup/restore", id)
		}
		upload := steps["Upload required PostgreSQL shard evidence"]
		if !regexp.MustCompile(`^actions/upload-artifact@[0-9a-f]{40}$`).MatchString(upload.Uses) || upload.If != "${{ always() }}" ||
			upload.With["name"] != requiredPostgresArtifactPrefix+"${{ steps.shard.outputs.number }}" ||
			upload.With["path"] != requiredPostgresEvidencePath || upload.With["if-no-files-found"] != "error" {
			return fmt.Errorf("%s invalid shard evidence upload", id)
		}
	}
	aggregate, ok := workflow.Jobs["postgres-migration"]
	if !ok || aggregate.Name != requiredPostgresJobName || aggregate.If != requiredPostgresAggregateGate ||
		!slices.Equal(aggregate.Needs, []string{"classify", "postgres-shard-1", "postgres-shard-2", "postgres-shard-3"}) ||
		aggregate.Defaults.Run.WorkingDirectory != "backend" {
		return fmt.Errorf("invalid PostgreSQL aggregate admission")
	}
	for key, value := range identity {
		if aggregate.Env[key] != value {
			return fmt.Errorf("aggregate has invalid identity %s", key)
		}
	}
	wantSteps := []string{"Require successful PostgreSQL shards", "Checkout", "Setup Go", "Download required PostgreSQL shard evidence", "Verify required PostgreSQL shards", "Upload required PostgreSQL evidence"}
	if len(aggregate.Steps) != len(wantSteps) {
		return fmt.Errorf("invalid aggregate step count")
	}
	for i, name := range wantSteps {
		gate := ""
		if i == 0 {
			gate = "${{ always() }}"
		}
		if aggregate.Steps[i].Name != name || aggregate.Steps[i].If != gate {
			return fmt.Errorf("invalid aggregate step %d", i)
		}
	}
	guard := aggregate.Steps[0]
	if guard.WorkingDirectory != "." {
		return fmt.Errorf("aggregate guard must run at the workspace root before checkout")
	}
	if !maps.Equal(guard.Env, map[string]string{
		"CLASSIFY_RESULT": "${{ needs.classify.result }}", "SHARD_1_RESULT": "${{ needs.postgres-shard-1.result }}",
		"SHARD_2_RESULT": "${{ needs.postgres-shard-2.result }}", "SHARD_3_RESULT": "${{ needs.postgres-shard-3.result }}",
	}) {
		return fmt.Errorf("invalid aggregate dependency results")
	}
	checkout := aggregate.Steps[1]
	if !checkoutFullSHAReference.MatchString(checkout.Uses) || checkout.With["ref"] != "${{ github.sha }}" {
		return fmt.Errorf("invalid aggregate checkout")
	}
	if !regexp.MustCompile(`^actions/setup-go@[0-9a-f]{40}$`).MatchString(aggregate.Steps[2].Uses) {
		return fmt.Errorf("invalid aggregate Go setup")
	}
	download := aggregate.Steps[3]
	if !regexp.MustCompile(`^actions/download-artifact@[0-9a-f]{40}$`).MatchString(download.Uses) || download.With["pattern"] != requiredPostgresArtifactPrefix+"*" ||
		download.With["path"] != "${{ runner.temp }}/pg-shards" || download.With["merge-multiple"] != "" {
		return fmt.Errorf("invalid aggregate download")
	}
	if aggregate.Steps[4].Run != requiredPostgresMergeCommand {
		return fmt.Errorf("invalid aggregate verifier")
	}
	upload := aggregate.Steps[5]
	if !regexp.MustCompile(`^actions/upload-artifact@[0-9a-f]{40}$`).MatchString(upload.Uses) || upload.With["name"] != "required-postgres-evidence" ||
		upload.With["path"] != requiredPostgresEvidencePath || upload.With["if-no-files-found"] != "error" {
		return fmt.Errorf("invalid aggregate upload")
	}
	return nil
}

func TestPostgresMigrationCIHasRequiredLifecycleSlices(t *testing.T) {
	if err := validateRequiredPostgresWorkflow(loadCIWorkflow(t)); err != nil {
		t.Fatal(err)
	}
	const retentionPackage = "./internal/backupasset/retention"
	intended := listGoTestNames(t, retentionPackage, `^TestLifecycle.*Postgres$`)
	if len(intended) == 0 {
		t.Fatal("lifecycle retention package has no PostgreSQL tests")
	}
	assertRequiredInventoryTests(t, retentionPackage, intended...)
	assertRequiredInventoryTests(t, "./internal/backupasset/runtime", "TestLifecycleSettledAuditDetailPurgePostgres")
}

func TestRequiredPostgresWorkflowRejectsBypasses(t *testing.T) {
	base := loadCIWorkflow(t)
	if err := validateRequiredPostgresWorkflow(base); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		job    string
		mutate func(*ciWorkflowJob)
	}{
		{"source-gate", "postgres-shard-1", func(j *ciWorkflowJob) { j.If = "false" }},
		{"missing-classify", "postgres-shard-2", func(j *ciWorkflowJob) { j.Needs = nil }},
		{"wrong-shard-name", "postgres-shard-3", func(j *ciWorkflowJob) { j.Name = "wrong" }},
		{"disabled-require", "postgres-shard-1", func(j *ciWorkflowJob) { j.Env["REQUIRE_POSTGRES_LEASE_TEST"] = "0" }},
		{"conditional-inventory", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[6].If = "false" }},
		{"missing-upload", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[7].Uses = "" }},
		{"conditional-protocol", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[5].If = "false" }},
		{"conditional-backup", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[8].If = "false" }},
		{"moving-checkout", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[0].With["ref"] = "main" }},
		{"unpinned-checkout", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[0].Uses = "actions/checkout@main" }},
		{"missing-identity", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[1].ID = "" }},
		{"wrong-artifact", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[7].With["name"] = "required-postgres-evidence" }},
		{"missing-runner", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[6].Run = "" }},
		{"missing-backup", "postgres-shard-1", func(j *ciWorkflowJob) { j.Steps[8].Run = "" }},
		{"extra-runner", "postgres-shard-1", func(j *ciWorkflowJob) {
			j.Steps = append(j.Steps, ciWorkflowStep{Name: "extra", Run: requiredPostgresRunnerCommand})
		}},
		{"direct-go-test", "postgres-shard-1", func(j *ciWorkflowJob) {
			j.Steps = append(j.Steps, ciWorkflowStep{Name: "extra", Run: "go test ./internal/database"})
		}},
		{"aggregate-skipped-on-failure", "postgres-migration", func(j *ciWorkflowJob) { j.If = requiredPostgresSourceGate }},
		{"aggregate-missing-shard", "postgres-migration", func(j *ciWorkflowJob) { j.Needs = j.Needs[:3] }},
		{"aggregate-guard-skipped", "postgres-migration", func(j *ciWorkflowJob) { j.Steps[0].If = "" }},
		{"aggregate-guard-before-checkout", "postgres-migration", func(j *ciWorkflowJob) { j.Steps[0].WorkingDirectory = "" }},
		{"aggregate-wrong-attempt", "postgres-migration", func(j *ciWorkflowJob) { j.Steps[3].With["pattern"] = "required-postgres-*" }},
		{"aggregate-merged-folders", "postgres-migration", func(j *ciWorkflowJob) { j.Steps[3].With["merge-multiple"] = "true" }},
		{"aggregate-skipped-verifier", "postgres-migration", func(j *ciWorkflowJob) { j.Steps[4].If = "false" }},
		{"aggregate-always-upload", "postgres-migration", func(j *ciWorkflowJob) { j.Steps[5].If = "${{ always() }}" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
			job := workflow.Jobs[tc.job]
			job.Env = maps.Clone(job.Env)
			job.Steps = slices.Clone(job.Steps)
			for i := range job.Steps {
				job.Steps[i].With = maps.Clone(job.Steps[i].With)
				job.Steps[i].Env = maps.Clone(job.Steps[i].Env)
			}
			tc.mutate(&job)
			workflow.Jobs[tc.job] = job
			if err := validateRequiredPostgresWorkflow(workflow); err == nil {
				t.Fatal("invalid PostgreSQL workflow accepted")
			}
		})
	}
	for _, id := range []string{"postgres-shard-1", "postgres-shard-2", "postgres-shard-3", "postgres-migration"} {
		t.Run("missing-"+id, func(t *testing.T) {
			workflow := ciWorkflow{Jobs: maps.Clone(base.Jobs)}
			delete(workflow.Jobs, id)
			if err := validateRequiredPostgresWorkflow(workflow); err == nil {
				t.Fatal("missing PostgreSQL job accepted")
			}
		})
	}
}

func TestCIShardAggregateRejectsUnsuccessfulPrerequisites(t *testing.T) {
	workflow := loadCIWorkflow(t)
	if err := validateRequiredPostgresWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	guard := workflow.Jobs["postgres-migration"].Steps[0]
	workspace := t.TempDir() // The runner has not checked out backend/ yet.
	guardCommand := func() *exec.Cmd {
		cmd := exec.Command("bash", "-c", guard.Run)
		cmd.Dir = filepath.Join(workspace, guard.WorkingDirectory)
		return cmd
	}
	keys := []string{"CLASSIFY_RESULT", "SHARD_1_RESULT", "SHARD_2_RESULT", "SHARD_3_RESULT"}
	for _, key := range keys {
		for _, result := range []string{"failure", "cancelled", "skipped", ""} {
			t.Run(key+"/"+result, func(t *testing.T) {
				cmd := guardCommand()
				for _, k := range keys {
					value := "success"
					if k == key {
						value = result
					}
					cmd.Env = append(cmd.Env, k+"="+value)
				}
				output, err := cmd.CombinedOutput()
				if err == nil || !strings.Contains(string(output), "Re-run all jobs") {
					t.Fatalf("expected failure with full rerun guidance: %v: %s", err, output)
				}
			})
		}
	}
	cmd := guardCommand()
	for _, key := range keys {
		cmd.Env = append(cmd.Env, key+"=success")
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("successful prerequisites rejected: %v: %s", err, output)
	}
}

func assertRequiredInventoryTests(t *testing.T, packagePath string, names ...string) {
	t.Helper()
	inventoryPath := filepath.Join("..", "..", "..", "scripts", "required-postgres-tests.json")
	inventory, err := requiredpostgres.Load(inventoryPath)
	if err != nil {
		t.Fatalf("load required PostgreSQL inventory: %v", err)
	}
	selected := map[string]requiredpostgres.Test{}
	for _, group := range inventory.Groups {
		if group.Package == packagePath {
			for _, test := range group.Tests {
				selected[test.Name] = test
			}
		}
	}
	native := map[string]bool{}
	for _, name := range listGoTestNames(t, packagePath, "^Test") {
		native[name] = true
	}
	for _, name := range names {
		test, ok := selected[name]
		if !ok || !slices.Contains(test.RequiredPaths, name) {
			t.Errorf("required PostgreSQL inventory omits direct required test %s/%s", packagePath, name)
		}
		if !native[name] {
			t.Errorf("native Go listing omits %s/%s", packagePath, name)
		}
	}
}

func listGoTestNames(t *testing.T, packagePath, selector string) []string {
	t.Helper()
	cmd := exec.Command("go", "test", packagePath, "-list", selector, "-count=1") //nolint:gosec // package and selector come from fixed test declarations
	cmd.Dir = filepath.Join("..", "..")
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GOFLAGS=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list Go tests for %s: %v\n%s", packagePath, err, output)
	}
	pattern := regexp.MustCompile(`^Test[A-Za-z0-9_]+$`)
	var names []string
	for _, line := range strings.Split(string(output), "\n") {
		if pattern.MatchString(line) {
			names = append(names, line)
		}
	}
	return names
}

func activeGoRaceTestArgs(run string) ([]string, bool) {
	for _, rawLine := range strings.Split(run, "\n") {
		fields := strings.Fields(strings.TrimSpace(rawLine))
		if len(fields) < 3 || fields[0] != "go" || fields[1] != "test" || !slices.Contains(fields[2:], "-race") {
			continue
		}
		return fields[2:], true
	}
	return nil, false
}
