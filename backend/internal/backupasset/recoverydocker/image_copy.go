package recoverydocker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"runtime"
	"strings"
)

// HasImage checks a previously loaded immutable ID without pulling a tag or
// opening the archive again during the final application launch authorization.
func (c *Client) HasImage(ctx context.Context, id ImageID) bool {
	if !validImageID(id) {
		return false
	}
	actual, status := c.inspectImage(ctx, string(id))
	return status == http.StatusOK && actual == id
}

// RestoreImage accepts only a single untagged docker save archive. Loading tags
// could silently move an unrelated host application's mutable image reference.
func (c *Client) RestoreImage(ctx context.Context, id ImageID, archive io.ReadSeeker) Status {
	if !validImageID(id) {
		return Rejected
	}
	if existing, code := c.inspectImage(ctx, string(id)); code == http.StatusOK {
		if existing == id {
			return OK
		}
		return Conflict
	} else if code != http.StatusNotFound {
		return Unavailable
	}
	if !ValidateImageCopy(archive, id, "linux/"+runtime.GOARCH) {
		return Rejected
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return Unavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker.local/v"+apiVersion+"/images/load?quiet=1", archive)
	if err != nil {
		return Rejected
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.http.Do(req)
	if err != nil {
		return Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok || resp.StatusCode != http.StatusOK {
		return Unknown
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	for {
		var msg struct {
			Error string `json:"error"`
		}
		err := dec.Decode(&msg)
		if err == io.EOF {
			break
		}
		if err != nil || msg.Error != "" {
			return Unknown
		}
	}
	got, code := c.inspectImage(ctx, string(id))
	if code != http.StatusOK || got != id {
		return Unknown
	}
	return OK
}

// ValidateImageCopy checks a docker save stream without extracting any files.
// The image ID is the digest of the exact platform-specific configuration.
func ValidateImageCopy(input io.Reader, id ImageID, platform string) bool {
	if !validImageID(id) {
		return false
	}
	configID := strings.TrimPrefix(string(id), "sha256:")
	var expected, observed string
	tr := tar.NewReader(input)
	manifest, index := false, false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return manifest && observed != "" && expected == observed
		}
		if err != nil {
			return false
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "." && h.Typeflag == tar.TypeDir {
			continue
		}
		if !validRelative(name) || h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
			return false
		}
		if name == "blobs/sha256/"+configID || name == configID+".json" {
			if observed != "" || h.Size > maxResponse {
				return false
			}
			raw, err := io.ReadAll(tr)
			digest := sha256.Sum256(raw)
			var config struct{ OS, Architecture string }
			if err != nil || hex.EncodeToString(digest[:]) != configID || json.Unmarshal(raw, &config) != nil || config.OS+"/"+config.Architecture != platform {
				return false
			}
			observed = name
		}
		switch name {
		case "repositories":
			if h.Size > maxResponse {
				return false
			}
			data, err := io.ReadAll(tr)
			var refs map[string]json.RawMessage
			if err != nil || json.Unmarshal(data, &refs) != nil || len(refs) != 0 {
				return false
			}
		case "manifest.json":
			if manifest || h.Size > maxResponse {
				return false
			}
			var list []struct {
				Config   string
				RepoTags []string
			}
			data, err := io.ReadAll(tr)
			if err != nil || json.Unmarshal(data, &list) != nil || len(list) != 1 || len(list[0].RepoTags) > 0 || strings.TrimSuffix(path.Base(list[0].Config), ".json") != strings.TrimPrefix(string(id), "sha256:") {
				return false
			}
			expected = list[0].Config
			manifest = true
		case "index.json":
			if index || h.Size > maxResponse {
				return false
			}
			var idx struct {
				Manifests []struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"manifests"`
			}
			data, err := io.ReadAll(tr)
			if err != nil || json.Unmarshal(data, &idx) != nil || len(idx.Manifests) != 1 {
				return false
			}
			for key := range idx.Manifests[0].Annotations {
				if key == "org.opencontainers.image.ref.name" || key == "io.containerd.image.name" {
					return false
				}
			}
			index = true
		}
	}
}
