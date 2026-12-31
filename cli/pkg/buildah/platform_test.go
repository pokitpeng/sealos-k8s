// Copyright © 2026 sealos-k8s contributors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package buildah

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/containers/image/v5/manifest"
	"github.com/containers/image/v5/transports"
	"github.com/opencontainers/go-digest"
	ociv1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestImageRefWithDigest(t *testing.T) {
	d := digest.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
	tests := []struct {
		in   string
		want string
	}{
		{
			in:   "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			want: "ghcr.io/pokitpeng/sealos-k8s/kubernetes@" + d.String(),
		},
		{
			in:   "localhost:5000/sealos/kubernetes:v1.36.8",
			want: "localhost:5000/sealos/kubernetes@" + d.String(),
		},
		{
			in:   "localhost:5000/sealos/kubernetes",
			want: "localhost:5000/sealos/kubernetes@" + d.String(),
		},
		{
			in:   "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:2222222222222222222222222222222222222222222222222222222222222222",
			want: "ghcr.io/pokitpeng/sealos-k8s/kubernetes@" + d.String(),
		},
		{
			in:   "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8@sha256:2222222222222222222222222222222222222222222222222222222222222222",
			want: "ghcr.io/pokitpeng/sealos-k8s/kubernetes@" + d.String(),
		},
	}

	for _, tt := range tests {
		got := imageRefWithDigest(tt.in, d)
		if got != tt.want {
			t.Errorf("imageRefWithDigest(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSelectDigestFromManifestList(t *testing.T) {
	amdDigest := digest.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	armDigest := digest.Digest("sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	attDigest := digest.Digest("sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc")

	ociIndex := ociv1.Index{
		MediaType: ociv1.MediaTypeImageIndex,
		Manifests: []ociv1.Descriptor{
			{
				MediaType: ociv1.MediaTypeImageManifest,
				Digest:    amdDigest,
				Size:      1024,
				Platform:  &ociv1.Platform{OS: "linux", Architecture: "amd64"},
			},
			{
				MediaType: ociv1.MediaTypeImageManifest,
				Digest:    armDigest,
				Size:      1024,
				Platform:  &ociv1.Platform{OS: "linux", Architecture: "arm64"},
			},
			{
				MediaType: ociv1.MediaTypeImageManifest,
				Digest:    attDigest,
				Size:      256,
				Platform:  &ociv1.Platform{OS: "unknown", Architecture: "unknown"},
			},
		},
	}
	ociIndex.SchemaVersion = 2
	rawOCI, err := json.Marshal(ociIndex)
	if err != nil {
		t.Fatal(err)
	}

	gotAMD, available, err := selectDigestFromManifestList(rawOCI, ociv1.MediaTypeImageIndex, ociv1.Platform{OS: "linux", Architecture: "amd64"})
	if err != nil || gotAMD != amdDigest {
		t.Fatalf("expected amd64 digest %s, got %s (err=%v)", amdDigest, gotAMD, err)
	}
	if len(available) != 2 || available[0] != "linux/amd64" || available[1] != "linux/arm64" {
		t.Fatalf("unexpected available platforms: %v", available)
	}

	gotARM, _, err := selectDigestFromManifestList(rawOCI, ociv1.MediaTypeImageIndex, ociv1.Platform{OS: "linux", Architecture: "aarch64"})
	if err != nil || gotARM != armDigest {
		t.Fatalf("expected arm64 digest %s, got %s (err=%v)", armDigest, gotARM, err)
	}

	// Missing architecture returns clear error listing available platforms.
	_, _, err = selectDigestFromManifestList(rawOCI, ociv1.MediaTypeImageIndex, ociv1.Platform{OS: "linux", Architecture: "ppc64le"})
	if err == nil || !strings.Contains(err.Error(), "linux/ppc64le") || !strings.Contains(err.Error(), "linux/amd64") {
		t.Fatalf("expected clear missing platform error, got %v", err)
	}

	// Docker Schema2 Manifest List
	dockerList := manifest.Schema2List{
		SchemaVersion: 2,
		MediaType:     manifest.DockerV2ListMediaType,
		Manifests: []manifest.Schema2ManifestDescriptor{
			{
				Schema2Descriptor: manifest.Schema2Descriptor{
					MediaType: manifest.DockerV2Schema2MediaType,
					Size:      512,
					Digest:    amdDigest,
				},
				Platform: manifest.Schema2PlatformSpec{OS: "linux", Architecture: "amd64"},
			},
			{
				Schema2Descriptor: manifest.Schema2Descriptor{
					MediaType: manifest.DockerV2Schema2MediaType,
					Size:      512,
					Digest:    armDigest,
				},
				Platform: manifest.Schema2PlatformSpec{OS: "linux", Architecture: "arm64"},
			},
		},
	}
	rawDocker, err := json.Marshal(dockerList)
	if err != nil {
		t.Fatal(err)
	}
	gotDockerARM, _, err := selectDigestFromManifestList(rawDocker, manifest.DockerV2ListMediaType, ociv1.Platform{OS: "linux", Architecture: "arm64"})
	if err != nil || gotDockerARM != armDigest {
		t.Fatalf("expected docker manifest list arm64 digest %s, got %s (err=%v)", armDigest, gotDockerARM, err)
	}
}

func TestParseFallbackRemoteReference(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{
			in:   "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			want: "docker://ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
		},
		{
			in:   "localhost:5000/sealos/kubernetes:v1.36.8",
			want: "docker://localhost:5000/sealos/kubernetes:v1.36.8",
		},
		{
			in:   "docker://ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			want: "docker://ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
		},
	}

	for _, tt := range tests {
		ref, err := parseFallbackRemoteReference(tt.in)
		if err != nil {
			t.Fatalf("parseFallbackRemoteReference(%q) failed: %v", tt.in, err)
		}
		got := transports.ImageName(ref)
		if got != tt.want {
			t.Errorf("parseFallbackRemoteReference(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
