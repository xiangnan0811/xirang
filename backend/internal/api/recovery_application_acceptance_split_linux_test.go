//go:build linux

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/backupasset/recovery"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/model"
)

// The split runner supplies two isolated, empty KVM guests. Only synthetic
// keys generated for this run are trusted, including by the observation CLI.
type splitFixture struct {
	mode, network string
	source, x, y  model.Node
	stop          func()
}

const splitDatabaseDir = "/restore/database"

func (s *splitFixture) target() map[string]any {
	return map[string]any{"target_node_id": s.y.ID, "absolute_destination": splitDatabaseDir}
}

func (c *coreAcceptance) splitCommand(side, input, command string) string {
	c.t.Helper()
	port := c.split.x.Port
	switch side {
	case "source":
		port = c.split.source.Port
	case "y":
		port = c.split.y.Port
	case "x":
	default:
		c.t.Fatal("unknown guest")
	}
	ctx, cancel := context.WithTimeout(c.t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh", "-F", "/dev/null", "-T", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+filepath.Join(c.root, "guest-hosts"), "-i", filepath.Join(c.root, "guest-key"), "-p", strconv.Itoa(port), "fixture@127.0.0.1", command)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		c.t.Fatalf("guest %s command failed: %v", side, err)
	}
	return strings.TrimSpace(string(out))
}

func (c *coreAcceptance) splitDocker(side, input string, args ...string) string {
	c.t.Helper()
	var command strings.Builder
	command.WriteString("docker --host=unix:///run/docker.sock")
	for _, arg := range args {
		command.WriteString(" '")
		command.WriteString(strings.ReplaceAll(arg, "'", `'\''`))
		command.WriteString("'")
	}
	return c.splitCommand(side, input, command.String())
}

func (s *splitFixture) engine(c *coreAcceptance, side string) func(string, ...string) string {
	return func(input string, args ...string) string { return c.splitDocker(side, input, args...) }
}

func (c *coreAcceptance) prepareSplit(mode string) {
	t := c.t
	key, err := os.ReadFile(filepath.Join(c.root, "guest-key"))
	coreCheck(t, err)
	hosts, err := os.ReadFile(filepath.Join(c.root, "guest-hosts"))
	coreCheck(t, err)
	known, err := os.OpenFile(os.Getenv("SSH_KNOWN_HOSTS_PATH"), os.O_APPEND|os.O_WRONLY, 0600)
	coreCheck(t, err)
	_, err = known.Write(hosts)
	coreCheck(t, err)
	coreCheck(t, known.Close())
	c.split = &splitFixture{mode: mode}
	c.split.source = c.guestNode("source", 22220, string(key))
	c.bootGuests("source")
	c.splitCommand("source", "", `set -o pipefail; cat /dev/vdb | docker load >/dev/null`)
	t.Log("source guest loaded offline PG image")
	c.splitCommand("source", "", `cat /dev/vdc >/restore/client.tar`)
}

func (c *coreAcceptance) guestNode(name string, port int, key string) model.Node {
	n := model.Node{Name: "guest-" + name, BackupDir: "guest-" + name, Host: "127.0.0.1", Port: port, Username: "fixture", AuthType: "key", PrivateKey: key}
	coreCheck(c.t, c.db.Create(&n).Error)
	return n
}

// Closing stdin stops the previous machines before the next pair starts.
// Each generation has distinct SSH keys, disks, ports and Engine identities.
func (c *coreAcceptance) bootGuests(set string) {
	t := c.t
	if c.split.stop != nil {
		c.split.stop()
	}
	cmd := exec.Command("/bin/bash", "-c", "source /split; run_split_guests")
	cmd.Env = append(os.Environ(), "XR_GUEST_SET="+set)
	cmd.Dir = c.root
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	coreCheck(t, err)
	output, err := cmd.StdoutPipe()
	coreCheck(t, err)
	coreCheck(t, cmd.Start())
	stopped := false
	c.split.stop = func() {
		if stopped {
			return
		}
		stopped = true
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("%s guests: %v", set, err)
		}
	}
	t.Cleanup(c.split.stop)
	scan := bufio.NewScanner(output)
	for scan.Scan() {
		if scan.Text() == "ready" {
			t.Logf("%s guest set ready", set)
			return
		}
	}
	t.Fatalf("%s guests failed to start: %v", set, scan.Err())
}

func (c *coreAcceptance) startSplitPair(successor bool) {
	t := c.t
	set, port := "first", 22221
	if successor {
		set, port = "successor", 22223
	}
	c.bootGuests(set)
	key, err := os.ReadFile(filepath.Join(c.root, "guest-key"))
	coreCheck(t, err)
	c.split.x = c.guestNode(set+"-x", port, string(key))
	c.split.y = c.guestNode(set+"-y", port+1, string(key))
	x, y := c.split.engine(c, "x"), c.split.engine(c, "y")
	if x("", "info", "--format={{.ID}}") == y("", "info", "--format={{.ID}}") || c.splitCommand("x", "", "stat -f -c %i /restore") == c.splitCommand("y", "", "stat -f -c %i /restore") {
		t.Fatal("distinct engines and filesystems required")
	}
	x("", "swarm", "init", "--advertise-addr", "192.168.88.1")
	token := x("", "swarm", "join-token", "-q", "manager")
	c.splitCommand("y", token+"\n", `read -r token && docker swarm join --advertise-addr 192.168.88.2 --token "$token" 192.168.88.1:2377`)
	c.newSplitNetwork()
	for _, side := range []string{"x", "y"} {
		version := c.splitCommand(side, "", "env -i PATH=/usr/local/bin:/usr/bin:/bin HOME=/nonexistent LC_ALL=C DOCKER_CONFIG=/dev/null DOCKER_HOST=unix:///var/run/docker.sock timeout 5 /usr/lib/docker/cli-plugins/docker-compose version --short")
		if version == "" {
			t.Fatal("missing guest Compose")
		}
		t.Logf("guest %s Compose %s", side, version)
	}
	c.assertNoSplitWrites()
	t.Log("independent X/Y guests, filesystems, cold engines and private encrypted overlay ready")
}

func (c *coreAcceptance) newSplitNetwork() {
	c.split.network = c.splitDocker("x", "", "network", "create", "--driver", "overlay", "--internal", "--attachable", "--opt", "encrypted", "fixture")
	if c.split.network == "" || c.splitDocker("y", "", "network", "inspect", "--format={{.Id}}", "fixture") != c.split.network {
		c.t.Fatal("overlay identity mismatch")
	}
}

func (c *coreAcceptance) assertNoSplitWrites() {
	for _, side := range []string{"x", "y"} {
		if c.splitCommand(side, "", "find /restore -mindepth 1 -print -quit") != "" || c.splitDocker(side, "", "ps", "-aq") != "" || c.splitDocker(side, "", "image", "ls", "-aq") != "" || c.splitDocker(side, "", "volume", "ls", "-q") != "" {
			c.t.Fatalf("unexpected target writes on %s", side)
		}
	}
}

func (c *coreAcceptance) rejectSplit(route, key, proof string, payload any, status int) {
	t := c.t
	raw, err := json.Marshal(payload)
	coreCheck(t, err)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/"+route, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	if proof != "" {
		r.Header.Set(handlers.StepUpHeaderName, proof)
	}
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	var body struct {
		Data struct{ Reason struct{ Code string } }
	}
	coreCheck(t, json.Unmarshal(w.Body.Bytes(), &body))
	if w.Code != status || (status == 409 && body.Data.Reason.Code != "split_target_unavailable") {
		t.Fatalf("%s HTTP %d reason=%s", route, w.Code, body.Data.Reason.Code)
	}
	var jobs int64
	coreCheck(t, c.db.Model(&model.BackupAssetRecoveryJob{}).Count(&jobs).Error)
	if jobs != 0 {
		t.Fatal("rejected request admitted a job")
	}
}

func (c *coreAcceptance) checkSplitRejections(payload map[string]any) {
	const route = "recovery-plans/guided"
	payload["database_target"] = map[string]any{"target_node_id": c.split.x.ID, "absolute_destination": splitDatabaseDir}
	c.rejectSplit(route, coreID(), "", payload, 400)
	payload["database_target"] = c.split.target()
	c.splitDocker("x", "", "network", "rm", c.split.network)
	c.rejectSplit(route, coreID(), "", payload, 409)
	plain := c.splitDocker("x", "", "network", "create", "--driver", "overlay", "--internal", "--attachable", "fixture")
	c.rejectSplit(route, coreID(), "", payload, 409)
	c.assertNoSplitWrites()
	c.splitDocker("x", "", "network", "rm", plain)
	c.newSplitNetwork()
	c.t.Log("same node, missing and unencrypted overlays rejected before target writes")
}

func (c *coreAcceptance) checkSplitPlan(id string, item coreSelection) {
	var p model.BackupAssetRecoveryPlan
	var y model.BackupAssetRecoverySplitTarget
	coreCheck(c.t, c.db.First(&p, "id=?", id).Error)
	coreCheck(c.t, c.db.First(&y, "plan_id=?", id).Error)
	if p.RecoveryPointID != item.point.ID || p.RepositoryID != item.point.RepositoryID || p.TargetNodeID != c.split.x.ID || p.DatabaseTargetNodeID != c.split.y.ID || y.TargetNodeID != c.split.y.ID || len(y.BindingDigest) != 64 || y.Evidence == "" {
		c.t.Fatal("two-target plan binding missing")
	}
}

func (c *coreAcceptance) rejectSplitDrift(base, key, proof string, payload any) {
	old := c.split.network
	c.splitDocker("x", "", "network", "rm", old)
	c.newSplitNetwork()
	if old == c.split.network {
		c.t.Fatal("network identity unchanged")
	}
	c.rejectSplit(base+"/guided-start", key, proof, payload, 409)
	c.assertNoSplitWrites()
	c.t.Log("replacement network invalidated the approved intent without writes")
}

// Run the HTTP client in the guest, outside its application container. Only
// idempotent reads may wait for a restarting database to accept connections.
func (c *coreAcceptance) guestHTTP(index int, method, note, want string) {
	auth := "author:fixture"
	if note == "denied" {
		auth = "author:incorrect"
	}
	args := ""
	if method == "GET" {
		args = "--retry 8 --retry-connrefused --retry-delay 1 --retry-max-time 20"
	}
	command := fmt.Sprintf(`curl -q -sS --noproxy '*' --max-time 4 %s -u %s -X %s -w '\n%%{http_code}' 'http://127.0.0.1:%d/?note=%s'`, args, auth, method, 19081+index, note)
	body, status, ok := strings.Cut(c.splitCommand("x", "", command), "\n")
	if !ok {
		status, body = body, ""
	}
	if strings.TrimSpace(status+" "+body) != want {
		c.t.Fatalf("X HTTP service %d action %s unexpected response", index+1, note)
	}
}

func (c *coreAcceptance) splitGET(job, path string, out any) {
	t := c.t
	r := httptest.NewRequest(http.MethodGet, "/api/v1/recovery-jobs/"+job+path, nil)
	r.Header.Set("Authorization", "Bearer "+c.token)
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("split job %s HTTP %d", path, w.Code)
	}
	var envelope struct{ Data json.RawMessage }
	coreCheck(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	coreCheck(t, json.Unmarshal(envelope.Data, out))
}

func (c *coreAcceptance) checkSplitItems(job string, terminal bool) {
	t := c.t
	var detail recovery.RecoveryJobView
	c.splitGET(job, "", &detail)
	p := detail.Progress
	if detail.ID != job || p.TransferConfirmedBytes == nil || p.TransferTotalBytes == nil || *p.TransferConfirmedBytes < 0 || *p.TransferConfirmedBytes > *p.TransferTotalBytes || p.TotalItems < 1 || p.TotalItems > 100 {
		t.Fatal("missing split job progress")
	}
	var total int64
	var retained, shared bool
	seen := map[string]bool{}
	// Exercise the one-item boundary, then traverse the same inventory
	// within the real API rate limit, including the final partial page.
	var first recovery.RecoveryJobItemPage
	c.splitGET(job, "/items?page=1&page_size=1", &first)
	if first.JobID != job || first.Page != 1 || first.Total != p.TotalItems || len(first.Items) != 1 {
		t.Fatal("invalid single-item page")
	}
	const pageSize = 10
	for page := 1; (page-1)*pageSize < int(p.TotalItems); page++ {
		var rows recovery.RecoveryJobItemPage
		c.splitGET(job, fmt.Sprintf("/items?page=%d&page_size=%d", page, pageSize), &rows)
		if rows.JobID != job || rows.Page != page || rows.Total != p.TotalItems || len(rows.Items) != min(pageSize, int(p.TotalItems)-(page-1)*pageSize) || (page == 1 && rows.Items[0].ID != first.Items[0].ID) {
			t.Fatal("invalid split page")
		}
		for _, item := range rows.Items {
			if item.ID == "" || seen[item.ID] {
				t.Fatal("duplicate split item")
			}
			seen[item.ID] = true
			switch item.Placement {
			case "source_only":
				if item.BytesWritten != 0 {
					t.Fatal("source-only file marked as written")
				}
				if item.EstimatedBytes > 0 && item.Outcome == recovery.RecoveryJobItemSucceeded {
					retained = true
					if item.VerifiedSize != item.EstimatedBytes {
						t.Fatal("inventory was not verified")
					}
				}
			case "application", "database":
				total += item.EstimatedBytes
			case "both":
				total += 2 * item.EstimatedBytes
				shared = shared || item.EstimatedBytes > 0
			default:
				t.Fatal("unassigned split item")
			}
		}
	}
	t.Logf("split job and %d paginated items: source-only=%t shared=%t confirmed=%d total=%d terminal=%t", len(seen), retained, shared, *p.TransferConfirmedBytes, total, terminal)
	if total != *p.TransferTotalBytes || !retained || !shared || terminal && *p.TransferConfirmedBytes != total {
		t.Fatal("split accounting mismatch")
	}
}

func (c *coreAcceptance) recheckSplit(d backupruntime.GuidedRecoveryDeliveryView) {
	t := c.t
	// The initial readiness check gates successful delivery. LastCheck and
	// GuidedReadiness represent a later, explicitly requested observation.
	t.Logf("initial split completed=%t started=%t recheck=%t lastCheck=%t readiness=%t", d.FinishedAt != nil, d.AppStarted != nil && *d.AppStarted, d.RecheckAvailable, d.LastCheck != nil, d.GuidedReadiness != nil)
	if d.Phase != "succeeded" || d.FinishedAt == nil || d.AppStarted == nil || !*d.AppStarted || !d.RecheckAvailable || d.LastCheck != nil || d.GuidedReadiness != nil {
		t.Fatal("unexpected initial split readiness evidence")
	}
	var check recovery.GuidedCheck
	if c.post("recovery-jobs/"+d.JobID+"/recheck", "", "", struct{}{}, &check) != 200 || check.Status != "ready" || !check.CheckedAt.After(*d.FinishedAt) {
		t.Fatalf("restarted split readiness=%s", check.Status)
	}
	var current backupruntime.GuidedRecoveryDeliveryView
	c.splitGET(d.JobID, "/delivery", &current)
	if current.Phase != d.Phase || current.LastCheck == nil || !current.LastCheck.CheckedAt.Equal(check.CheckedAt) || current.GuidedReadiness == nil || current.GuidedReadiness.Status != "ready" || !current.GuidedReadiness.CheckedAt.Equal(check.CheckedAt) || !slices.Equal(d.DatabaseContainerIDs, current.DatabaseContainerIDs) {
		t.Fatal("recheck was not recorded against the original split delivery")
	}
	t.Log("both guest HTTP ports read and written after X/Y restart; manual readiness persisted")
}

// Log only counts, public stage names and presence flags. Never emit private
// frames, paths, credentials, identifiers or values from the file-key map.
type splitStageLog struct {
	started, next time.Time
	last          string
}

func (s *splitStageLog) observe(c *coreAcceptance, d backupruntime.GuidedRecoveryDeliveryView, terminal bool) bool {
	t := c.t
	now := time.Now()
	if s.started.IsZero() {
		s.started = now
	}
	if !terminal && now.Before(s.next) {
		return false
	}
	s.next = now.Add(3 * time.Second)
	var row model.BackupAssetRecoveryDelivery
	coreCheck(t, c.db.Select("revision", "encrypted_execution_receipts").Take(&row, "job_id=?", d.JobID).Error)
	var receipt struct {
		Prepare bool `json:"prepare_dispatched"`
		Payload *struct{}
		Split   struct {
			Pending, ClaimDigest         string
			Workspace, Cleaned, Verified bool
			Payload                      *struct{}
			Files                        map[string]bool
		}
	}
	if row.EncryptedExecutionReceipts != "" {
		coreCheck(t, json.Unmarshal([]byte(row.EncryptedExecutionReceipts), &receipt))
	}
	var stats struct{ Completed, Retained int64 }
	coreCheck(t, c.db.Model(&model.BackupAssetRecoveryJobItem{}).Select("count(*) as completed, count(case when source_only and estimated_bytes>0 then 1 end) as retained").Where("job_id=? AND outcome=?", d.JobID, "succeeded").Scan(&stats).Error)
	y := receipt.Split
	stage := ""
	index := 0
	var confirmed, transferred int64
	if p := d.Progress; p != nil {
		stage = p.Stage
		if p.ItemIndex != nil {
			index = *p.ItemIndex
		}
		if p.TransferConfirmedBytes != nil {
			confirmed = *p.TransferConfirmedBytes
		}
		if p.TransferredBytes != nil {
			transferred = *p.TransferredBytes
		}
	}
	state := fmt.Sprintf("rev=%d X=%s prepared=%t payload=%t Y=%s workspace=%t payload=%t files=%d pending=%t claim=%t cleaned=%t verified=%t completed=%d retained=%d stage=%s item=%d", row.Revision, d.Phase, receipt.Prepare, receipt.Payload != nil, d.DatabasePhase, y.Workspace, y.Payload != nil, len(y.Files), y.Pending != "", y.ClaimDigest != "", y.Cleaned, y.Verified, stats.Completed, stats.Retained, stage, index)
	if terminal || state != s.last {
		t.Logf("split +%s %s confirmed=%d transferred=%d", now.Sub(s.started).Round(time.Second), state, confirmed, transferred)
		s.last = state
	}
	return stats.Retained > 0
}
func (c *coreAcceptance) splitFailureDetails(id string) {
	t := c.t
	var j model.BackupAssetRecoveryJob
	var a model.BackupAssetRecoveryAttempt
	var d model.BackupAssetRecoveryDelivery
	coreCheck(t, c.db.Select("state", "failure_category", "workspace_phase").First(&j, "id=?", id).Error)
	coreCheck(t, c.db.Select("mutation_armed").Where("job_id=?", id).Order("created_at desc").Take(&a).Error)
	coreCheck(t, c.db.Select("revision", "encrypted_execution_receipts").First(&d, "job_id=?", id).Error)
	var effects struct {
		Pending *struct {
			Kind recovery.GuidedLaunchEffectKind
		} `json:"pending_effect"`
		Effects []struct{ ServicesEvidence []struct{} }
	}
	coreCheck(t, json.Unmarshal([]byte(d.EncryptedExecutionReceipts), &effects))
	serviceCount := 0
	for _, e := range effects.Effects {
		serviceCount += len(e.ServicesEvidence)
	}
	t.Logf("pending compose=%t recorded effects=%d services=%d", effects.Pending != nil && effects.Pending.Kind == recovery.GuidedLaunchComposeUp, len(effects.Effects), serviceCount)
	// The guests disappear on return. Observe before cleanup, never invoke
	// another launch, create or start to resolve an unknown delivery.
	for _, side := range []string{"x", "y"} {
		project := "xirang-" + id
		filter := "--filter=label=com.docker.compose.project=" + project
		ids := strings.Fields(c.splitDocker(side, "", "ps", "-aq", "--no-trunc", filter))
		generated := c.splitCommand(side, "", `find /restore -name '.xirang-compose-*.json' -printf x`)
		events := strings.Fields(c.splitCommand(side, "", `docker events --since 0 --until "$(date +%s)" --filter type=container `+filter+` --format '{{.Action}}'`))
		var creates, starts, dies int
		for _, e := range events {
			switch e {
			case "create":
				creates++
			case "start":
				starts++
			case "die":
				dies++
			}
		}
		t.Logf("guest %s management files=%d containers=%d events create=%d start=%d die=%d", side, len(generated), len(ids), creates, starts, dies)
		for _, container := range ids {
			state := c.splitDocker(side, "", "inspect", `--format={{.State.Status}} networks={{len .NetworkSettings.Networks}} bindings={{len .HostConfig.PortBindings}} ports={{len .NetworkSettings.Ports}} mode={{if eq .HostConfig.NetworkMode "fixture"}}overlay{{else if eq .HostConfig.NetworkMode "`+project+`_default"}}bridge{{else}}other{{end}}`, container)
			t.Logf("guest %s %s", side, state)
		}
	}
	t.Logf("job state=%s failure=%s workspace=%s armed=%t delivery revision=%d", j.State, j.FailureCategory, j.WorkspacePhase, a.MutationArmed, d.Revision)
	var rows []struct {
		Outcome string
		Count   int64
	}
	coreCheck(t, c.db.Model(&model.BackupAssetRecoveryJobItem{}).Select("outcome,count(*) as count").Where("job_id=?", id).Group("outcome").Scan(&rows).Error)
	t.Logf("job outcomes=%v", rows)
	var first struct {
		Ordinal       int
		Kind, Failure string
		Inventory     bool
	}
	coreCheck(t, c.db.Table("backup_asset_recovery_job_items i").Select("i.ordinal, p.entry_type as kind, i.failure_category as failure, c.normalized_path='.xirang-sources.json' as inventory").Joins("JOIN backup_asset_recovery_plan_items p ON p.id=i.plan_item_id JOIN catalog_entries c ON c.generation_id=p.catalog_generation_id AND c.entry_id=p.entry_id").Where("i.job_id=? AND i.outcome<>?", id, "succeeded").Order("i.ordinal").Limit(1).Scan(&first).Error)
	if first.Kind != "" {
		t.Logf("first incomplete ordinal=%d kind=%s inventory=%t failure=%s", first.Ordinal, first.Kind, first.Inventory, first.Failure)
	}
}

// Read the owner-facing receipt separately from the runtime's terminal view.
func (c *coreAcceptance) verifySplitReceipt(d backupruntime.GuidedRecoveryDeliveryView, project string) bool {
	t := c.t
	r := httptest.NewRequest(http.MethodGet, "/api/v1/recovery-jobs/"+d.JobID+"/delivery", nil)
	r.Header.Set("Authorization", "Bearer "+c.token)
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	var response struct {
		Data struct {
			JobID     string `json:"job_id"`
			Phase     string `json:"phase"`
			Node      uint   `json:"database_target_node_id"`
			Directory string `json:"database_absolute_destination"`
			Published bool   `json:"database_files_published"`
			PhaseY    string `json:"database_phase"`
			Verified  bool   `json:"database_connection_verified"`
		}
	}
	coreCheck(t, json.Unmarshal(w.Body.Bytes(), &response))
	v := response.Data
	t.Logf("split HTTP %d X=%s Y=%s published=%t verified=%t stage=%s code=%s", w.Code, v.Phase, v.PhaseY, v.Published, v.Verified, d.StoppedStage, d.FailureCode)
	if w.Code != 200 || v.JobID != d.JobID || v.Phase != d.Phase || v.Node != c.split.y.ID || v.Directory != splitDatabaseDir || !v.Published || v.PhaseY != "succeeded" || d.DatabaseStatus != "imported" {
		t.Fatal("missing independent Y import receipt")
	}
	var history backupruntime.GuidedJobList
	r = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/recovery-jobs?target_node_id=%d", c.split.y.ID), nil)
	r.Header.Set("Authorization", "Bearer "+c.token)
	w = httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	var envelope struct{ Data json.RawMessage }
	coreCheck(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	coreCheck(t, json.Unmarshal(envelope.Data, &history))
	if w.Code != 200 || len(history.Items) != 1 || history.Items[0].JobID != d.JobID || history.Items[0].TargetNodeID != c.split.x.ID || history.Items[0].DatabaseTargetNodeID != c.split.y.ID || history.Items[0].DatabaseNodeName != c.split.y.Name {
		t.Fatal("Y-filtered recovery history missing or ambiguous")
	}
	t.Log("Y-filtered HTTP history returned the matching X/Y job")
	if c.split.mode == "split-failure" {
		if v.Verified || d.Phase != "failed" || d.FailureCode != "launch_failed" || (d.AppStarted != nil && *d.AppStarted) || c.splitDocker("x", "", "ps", "-aq") != "" || len(d.DatabaseContainerIDs) != 1 || c.splitDocker("y", "", "ps", "-q", "--no-trunc", "--filter=label=com.docker.compose.project="+project) != d.DatabaseContainerIDs[0] {
			t.Fatal("failed X verification must preserve Y and never launch X")
		}
		if c.splitDocker("y", "SELECT body FROM notes ORDER BY id;", "exec", "-i", d.DatabaseContainerIDs[0], "psql", "-XqAt", "-U", "writer", "-d", "app") != "history-a" {
			t.Fatal("Y import is not readable after X connection failure")
		}
		// pg_verify may legitimately load both images, but no Compose
		// container may have started, even if it was subsequently removed.
		if c.splitCommand("x", "", `docker events --since 0 --until "$(date +%s)" --filter type=container --filter event=start --filter label=com.docker.compose.project=`+project+` --format '{{.Action}}'`) != "" {
			t.Fatal("application started before X verification")
		}
		t.Log("unavailable data plane retained Y import and prevented application startup")
		return true
	}
	if !v.Verified {
		t.Fatal("no successful X connection verification")
	}
	return false
}

func (c *coreAcceptance) verifySplitPlacement(d backupruntime.GuidedRecoveryDeliveryView, project string, ids map[string]string) {
	t := c.t
	pgArchive := strings.TrimPrefix(c.pgImage, "sha256:") + ".tar"
	expected := []string{"600 a.dump", "600 b.dump"}
	for _, dir := range []string{"project-a", "project-b"} {
		expected = append(expected, "700 "+dir, "700 "+dir+"/.xirang-images", "600 "+dir+"/.xirang-images/"+pgArchive)
	}
	files := strings.Split(c.splitCommand("y", "", "find /restore/database -mindepth 1 -printf '%m %P\\n'"), "\n")
	slices.Sort(expected)
	slices.Sort(files)
	if !slices.Equal(files, expected) {
		t.Fatal("Y files or permissions exceed database allocation")
	}
	if c.splitCommand("x", "", `find /restore \( -name '*.dump' -o -name .xirang-sources.json -o -name PG_VERSION \) -print -quit`) != "" {
		t.Fatal("database data delivered to X")
	}
	for _, side := range []string{"x", "y"} {
		if len(strings.Fields(c.splitDocker(side, "", "ps", "-aq"))) != 2 {
			t.Fatalf("unexpected containers on %s", side)
		}
		role := "web"
		if side == "y" {
			role = "db"
		}
		for i := 1; i <= 2; i++ {
			name := fmt.Sprintf("p%d-%s", i, role)
			id := c.splitDocker(side, "", "ps", "-q", "--no-trunc", "--filter=label=com.docker.compose.project="+project, "--filter=label=com.docker.compose.service="+name)
			if len(id) != 64 || (side == "x" && ids[name] != id) || (side == "y" && !slices.Contains(d.DatabaseContainerIDs, id)) {
				t.Fatalf("unbound %s service %s", side, name)
			}
			ids[name] = id
			want := "0 1 " + c.split.network
			if side == "x" {
				want = "1 2 " + c.split.network
				if c.splitDocker(side, "", "inspect", "--format={{.HostConfig.NetworkMode}}", id) != project+"_default" {
					t.Fatal("X business port is not on the verified project bridge")
				}
				if c.splitDocker(side, "", "inspect", `--format={{(index .NetworkSettings.Networks "`+project+`_default").NetworkID}}`, id) != c.splitDocker(side, "", "network", "inspect", "--format={{.Id}}", project+"_default") {
					t.Fatal("wrong X application bridge")
				}
				if c.splitDocker(side, "", "port", id, "9090/tcp") != fmt.Sprintf("127.0.0.1:%d", 19080+i) {
					t.Fatal("unexpected X mapping")
				}
			}
			if c.splitDocker(side, "", "inspect", `--format={{len .HostConfig.PortBindings}} {{len .NetworkSettings.Networks}} {{(index .NetworkSettings.Networks "fixture").NetworkID}}`, id) != want {
				t.Fatalf("unexpected network or ports for %s", name)
			}
		}
	}
	// A disposable client outside the dedicated overlay has no route to Y.
	ip := c.splitDocker("y", "", "inspect", `--format={{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}`, ids["p1-db"])
	if ip == "" || c.splitDocker("x", "", "run", "--rm", "--pull=never", "--network=bridge", "--entrypoint=sh", c.pgImage, "-c", `pg_isready -h "$1" -t 3 >/dev/null; echo $?`, "sh", ip) != "2" {
		t.Fatal("database reachable outside the private overlay")
	}
	t.Log("X and Y allocations, cold images, network membership and third-party isolation verified")
}
