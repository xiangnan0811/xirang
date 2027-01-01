package recoverydocker

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestImageArchiveRejectsHostTagAndOtherID(t *testing.T) {
	config := `{"os":"linux","architecture":"amd64"}`
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(config)))
	for _, tc := range []struct {
		tags, config, platform string
		want                   bool
	}{
		{`null`, id, "linux/amd64", true},
		{`["existing:latest"]`, id, "linux/amd64", false},
		{`[]`, strings.Repeat("b", 64), "linux/amd64", false},
		{`[]`, id, "linux/arm64", false},
	} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		add := func(name, content string) {
			t.Helper()
			if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0600}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		add("blobs/sha256/"+id, config)
		add("manifest.json", `[{"Config":"blobs/sha256/`+tc.config+`","RepoTags":`+tc.tags+`}]`)
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if ValidateImageCopy(&b, ImageID("sha256:"+id), tc.platform) != tc.want {
			t.Fatalf("wrong archive decision for %s %s", tc.tags, tc.platform)
		}
	}
}
