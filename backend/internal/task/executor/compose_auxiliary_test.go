package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func TestComposeAuxiliarySuccessorIndex(t *testing.T) {
	for _, tc := range []struct{ ref, repository, target string }{
		{"redis:7", "docker.io/library/redis", "/data"},
		{"docker.io/valkey/valkey:8", "valkey/valkey", "/data"},
		{"nginx:1.29-alpine", "library/nginx", "/usr/share/nginx/html"},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			repoDigest := tc.repository + "@sha256:" + strings.Repeat("a", 64)
			hash := strings.Repeat("b", 64)
			id := "sha256:" + hash
			original := recoverylaunch.ComposeService{Name: "p2-cache", Image: tc.ref, Mounts: []recoverylaunch.DataMount{{Source: "./state", Type: recoverylaunch.Directory, Target: tc.target}}}
			evidence := RecoverySourceEvidence{ServiceIDs: map[string]string{original.Name: strings.Repeat("c", 64)}, ServiceImages: map[string]string{original.Name: id}, ServiceRepositoryDigests: map[string]string{original.Name: repoDigest}, PGDigests: map[string][]string{"db": {strings.Repeat("d", 64)}}}
			ctx := WithRecoverySourceEvidence(t.Context(), evidence)
			delete(evidence.ServiceRepositoryDigests, original.Name)
			if _, ok := recoveredImageCopy(evidence, original, id, "linux/amd64"); ok {
				t.Fatal("reconstructed missing origin from tag")
			}
			snapshot, _ := RecoverySourceEvidenceFromContext(ctx)
			copy, ok := recoveredImageCopy(snapshot, original, id, "linux/amd64")
			if !ok {
				t.Fatal("valid immutable evidence refused")
			}
			dir := t.TempDir()
			if err := writeImageIndex(dir, composeProject{Images: map[string]recoverylaunch.ImageCopy{tc.ref: copy}}); err != nil {
				t.Fatal(err)
			}
			items := []recoverylaunch.Entry{{Path: "compose.yaml", Type: recoverylaunch.RegularFile}, {Path: "state", Type: recoverylaunch.Directory}, {Path: ".xirang-images", Type: recoverylaunch.Directory}, {Path: ".xirang-images/index.json", Type: recoverylaunch.RegularFile}, {Path: ".xirang-images/" + hash + ".tar", Type: recoverylaunch.RegularFile}}
			result, spec, err := recoverylaunch.CompileProjects(items, func(name string) ([]byte, error) {
				if name == "compose.yaml" {
					return []byte("services:\n  cache:\n    image: " + tc.ref + "\n    volumes: ['./state:" + tc.target + "']\n"), nil
				}
				return os.ReadFile(filepath.Join(dir, "index.json"))
			})
			if err != nil || result.Status != recoverylaunch.Supported || len(spec.Services) != 1 {
				t.Fatal("published successor index not restorable")
			}
			restored := spec.Services[0]
			if restored.Copy == nil || restored.Copy.Digest != repoDigest || restored.Copy.ID != id || !recoverylaunch.IndependentAuxiliary(restored, restored.Copy.Digest) {
				t.Fatal("ordinary image lost verified origin")
			}
			if _, ok := recoveredImageCopy(snapshot, original, "sha256:"+strings.Repeat("e", 64), "linux/amd64"); ok {
				t.Fatal("image replacement inherited origin")
			}
			for _, ref := range []string{"private/redis:7", tc.ref + "@sha256:" + strings.Repeat("f", 64)} {
				changed := original
				changed.Image = ref
				if _, ok := recoveredImageCopy(snapshot, changed, id, "linux/amd64"); ok {
					t.Fatal("conflicting reference inherited origin")
				}
			}
			original.Mounts[0].Target = "/config"
			if _, ok := recoveredImageCopy(snapshot, original, id, "linux/amd64"); ok {
				t.Fatal("unknown mount accepted")
			}
		})
	}
}
