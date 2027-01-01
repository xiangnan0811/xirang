package recoverytarget

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverydocker"
)

type splitOrderEngine struct{ coldProbeEngine }

func (*splitOrderEngine) ComposeVacant(context.Context, string, []string) recoverydocker.Status {
	return recoverydocker.OK
}
func (*splitOrderEngine) ComposeEvidence(context.Context, string, []string, []string) ([]recoverydocker.ComposeServiceEvidence, recoverydocker.Status) {
	panic("unexpected local database lookup")
}

// Stop at the last local overlay gate. The project must have been compiled
// and durably written, but no real Docker process or network is needed.
func TestSplitComposeUpDoesNotRepeatLogin(t *testing.T) {
	for _, mode := range []string{"launch", "evicted", "missing_identity", "wrong_client", "followup"} {
		t.Run(mode, func(t *testing.T) {
			cmd, spec := splitComposeFixture(t)
			cmd.Action = "compose_up"
			cmd.PGSplit.Clients = nil
			cmd.DatabaseServices = nil
			cmd.PGContainers = []string{launchContainerID}
			cmd.PGSplit.Identities = []string{strings.Repeat("8", 64)}
			engine := &splitOrderEngine{}
			for _, s := range spec.Services {
				engine.loads = append(engine.loads, s.Copy.ID)
			}
			switch mode {
			case "evicted":
				engine.loads = engine.loads[:1]
			case "missing_identity":
				cmd.PGSplit.Identities = nil
			case "wrong_client":
				spec.Services[1].Environment["PGUSER"] = "other"
			case "followup":
				cmd.Action = "pg_verify"
				cmd.PGSplit.ApplicationContainers = []string{strings.Repeat("9", 64)}
			}
			dir := t.TempDir()
			fd, err := os.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := fd.Close(); err != nil {
					t.Errorf("close directory: %v", err)
				}
			}()
			request := Request{JobID: strings.Repeat("2", 32), Root: dir, Name: "published", Launch: cmd}
			var probes, checks int
			deps := composeChecks{binary: func() (string, bool) { return filepath.Join(dir, "no-command"), true }, network: func(_ context.Context, n PGNetwork, ids []string) bool {
				if n != cmd.PGSplit.Application || (mode == "followup") != (len(ids) > 0) {
					t.Fatal("wrong network or application membership")
				}
				checks++
				return checks == 1
			}, verify: func(_ *preparedPGImport, _ context.Context, _ string) recoverydocker.Status {
				probes++
				return recoverydocker.NotReady
			}}
			result := composeUpWithChecks(request, int(fd.Fd()), "", spec, engine, func() bool { return true }, nil, deps)
			data, readErr := os.ReadFile(filepath.Join(dir, ".xirang-compose-"+request.JobID+".json"))
			if mode == "followup" {
				if probes != 1 || result.Launch == nil || result.Launch.Status != recoverydocker.NotReady || !os.IsNotExist(readErr) {
					t.Fatal("follow-up skipped the live check")
				}
				return
			}
			if probes != 0 {
				t.Fatal("second login raced the final Y membership check")
			}
			if mode == "launch" {
				if checks != 2 || result.Outcome != Unknown || readErr != nil || !strings.Contains(string(data), "client:1") && !strings.Contains(string(data), strings.Repeat("b", 64)) || strings.Contains(string(data), "postgres:17") {
					t.Fatalf("expected app-only project before X drift refusal: checks=%d outcome=%s read=%v", checks, result.Outcome, readErr)
				}
			} else if checks != 1 || !os.IsNotExist(readErr) || result.Launch == nil || (result.Launch.Status != recoverydocker.Rejected && result.Launch.Status != recoverydocker.Unavailable) {
				t.Fatalf("invalid launch passed the guard: %s", result.Outcome)
			}
		})
	}
}
