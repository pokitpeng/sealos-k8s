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

package registry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/exec"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

func buildPlatformTestImage(t *testing.T, arch string, mediaType types.MediaType) (v1.Image, v1.Hash) {
	t.Helper()
	img, err := random.Image(512, 1)
	if err != nil {
		t.Fatalf("random.Image failed: %v", err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatalf("ConfigFile failed: %v", err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = "linux"
	cfg.Architecture = arch
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatalf("mutate.ConfigFile failed: %v", err)
	}
	if mediaType != "" {
		img = mutate.MediaType(img, mediaType)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatalf("Digest failed: %v", err)
	}
	return img, d
}

func pushTestImageToRegistry(t *testing.T, regAddr, repo, tag string, img v1.Image) {
	t.Helper()
	ref, err := name.NewTag(fmt.Sprintf("%s/%s:%s", regAddr, repo, tag), name.Insecure)
	if err != nil {
		t.Fatalf("name.NewTag failed: %v", err)
	}
	if err := remote.Write(ref, img); err != nil {
		t.Fatalf("remote.Write(%s) failed: %v", ref, err)
	}
}

func TestMergeMultiArchRegistryFreshDockerAndOCI(t *testing.T) {
	ctx := context.Background()

	amdDir := t.TempDir()
	armDir := t.TempDir()
	mergedDir := t.TempDir()
	targetDir := t.TempDir()

	// Populate amd64 source registry directory.
	amdAddr, closeAMD, err := startLocalRegistry(ctx, amdDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(amdDir) failed: %v", err)
	}
	pauseAMD, pauseAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	proxyAMD, proxyAMDDigest := buildPlatformTestImage(t, "amd64", types.OCIManifestSchema1)
	onlyAMD, onlyAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, amdAddr, "library/pause", "3.10.2", pauseAMD)
	pushTestImageToRegistry(t, amdAddr, "k8s/kube-proxy", "v1.36.8", proxyAMD)
	pushTestImageToRegistry(t, amdAddr, "only/amd64-tool", "v1", onlyAMD)
	closeAMD()

	// Populate arm64 source registry directory.
	armAddr, closeARM, err := startLocalRegistry(ctx, armDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(armDir) failed: %v", err)
	}
	pauseARM, pauseARMDigest := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	proxyARM, proxyARMDigest := buildPlatformTestImage(t, "arm64", types.OCIManifestSchema1)
	onlyARM, onlyARMDigest := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, armAddr, "library/pause", "3.10.2", pauseARM)
	pushTestImageToRegistry(t, armAddr, "k8s/kube-proxy", "v1.36.8", proxyARM)
	pushTestImageToRegistry(t, armAddr, "only/arm64-tool", "v1", onlyARM)
	closeARM()

	if pauseAMDDigest == pauseARMDigest {
		t.Fatalf("expected distinct digests for amd64 and arm64 pause images")
	}

	// Merge both local directories into mergedDir.
	if err := mergeRegistryDirsToDir(ctx, []string{amdDir, armDir}, mergedDir); err != nil {
		t.Fatalf("mergeRegistryDirsToDir failed: %v", err)
	}

	// Sync mergedDir to a fresh target HTTP distribution/registry (simulating master0).
	targetAddr, closeTarget, err := startLocalRegistry(ctx, targetDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(targetDir) failed: %v", err)
	}
	defer closeTarget()

	if err := syncMergedViaHTTP(ctx, targetAddr, mergedDir); err != nil {
		t.Fatalf("syncMergedViaHTTP failed: %v", err)
	}

	// 1. Verify Docker Schema2 shared tag became Docker Manifest List with both platforms.
	pauseRef, err := name.NewTag(fmt.Sprintf("%s/library/pause:3.10.2", targetAddr), name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	pauseIdx, err := remote.Index(pauseRef)
	if err != nil {
		t.Fatalf("remote.Index(pause) failed: %v", err)
	}
	pauseMT, err := pauseIdx.MediaType()
	if err != nil {
		t.Fatal(err)
	}
	if pauseMT != types.DockerManifestList {
		t.Fatalf("expected DockerManifestList for Docker Schema2 images, got %s", pauseMT)
	}
	pauseManifest, err := pauseIdx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(pauseManifest.Manifests) != 2 {
		t.Fatalf("expected 2 platform manifests for pause, got %d", len(pauseManifest.Manifests))
	}

	gotPauseAMD, err := remote.Image(pauseRef, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil {
		t.Fatalf("remote.Image(pause, amd64) failed: %v", err)
	}
	gotPauseAMDDigest, _ := gotPauseAMD.Digest()
	if gotPauseAMDDigest != pauseAMDDigest {
		t.Fatalf("pause amd64 digest = %s, want %s", gotPauseAMDDigest, pauseAMDDigest)
	}

	gotPauseARM, err := remote.Image(pauseRef, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "arm64"}))
	if err != nil {
		t.Fatalf("remote.Image(pause, arm64) failed: %v", err)
	}
	gotPauseARMDigest, _ := gotPauseARM.Digest()
	if gotPauseARMDigest != pauseARMDigest {
		t.Fatalf("pause arm64 digest = %s, want %s", gotPauseARMDigest, pauseARMDigest)
	}

	// 2. Verify OCI shared tag became OCI Image Index with both platforms.
	proxyRef, err := name.NewTag(fmt.Sprintf("%s/k8s/kube-proxy:v1.36.8", targetAddr), name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	proxyIdx, err := remote.Index(proxyRef)
	if err != nil {
		t.Fatalf("remote.Index(kube-proxy) failed: %v", err)
	}
	proxyMT, err := proxyIdx.MediaType()
	if err != nil {
		t.Fatal(err)
	}
	if proxyMT != types.OCIImageIndex {
		t.Fatalf("expected OCIImageIndex for OCI images, got %s", proxyMT)
	}
	gotProxyAMD, err := remote.Image(proxyRef, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil {
		t.Fatalf("remote.Image(kube-proxy, amd64) failed: %v", err)
	}
	if d, _ := gotProxyAMD.Digest(); d != proxyAMDDigest {
		t.Fatalf("kube-proxy amd64 digest = %s, want %s", d, proxyAMDDigest)
	}
	gotProxyARM, err := remote.Image(proxyRef, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "arm64"}))
	if err != nil {
		t.Fatalf("remote.Image(kube-proxy, arm64) failed: %v", err)
	}
	if d, _ := gotProxyARM.Digest(); d != proxyARMDigest {
		t.Fatalf("kube-proxy arm64 digest = %s, want %s", d, proxyARMDigest)
	}

	// 3. Verify single-arch-only tags are preserved untouched.
	onlyAMDRef, _ := name.NewTag(fmt.Sprintf("%s/only/amd64-tool:v1", targetAddr), name.Insecure)
	onlyAMDDesc, err := remote.Get(onlyAMDRef)
	if err != nil {
		t.Fatalf("remote.Get(only/amd64-tool) failed: %v", err)
	}
	if onlyAMDDesc.MediaType.IsIndex() || onlyAMDDesc.Digest != onlyAMDDigest {
		t.Fatalf("expected single-arch amd64-tool digest %s, got mediaType=%s digest=%s", onlyAMDDigest, onlyAMDDesc.MediaType, onlyAMDDesc.Digest)
	}

	onlyARMRef, _ := name.NewTag(fmt.Sprintf("%s/only/arm64-tool:v1", targetAddr), name.Insecure)
	onlyARMDesc, err := remote.Get(onlyARMRef)
	if err != nil {
		t.Fatalf("remote.Get(only/arm64-tool) failed: %v", err)
	}
	if onlyARMDesc.MediaType.IsIndex() || onlyARMDesc.Digest != onlyARMDigest {
		t.Fatalf("expected single-arch arm64-tool digest %s, got mediaType=%s digest=%s", onlyARMDigest, onlyARMDesc.MediaType, onlyARMDesc.Digest)
	}
}

func TestMergeMultiArchRegistryIncrementalScaleUp(t *testing.T) {
	ctx := context.Background()

	masterDir := t.TempDir()
	armDir := t.TempDir()

	// Step 1: master0 initially has ONLY single-arch amd64 images (pre-existing cluster).
	masterAddr, closeMaster, err := startLocalRegistry(ctx, masterDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(masterDir) failed: %v", err)
	}
	defer closeMaster()

	pauseAMD, pauseAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	corednsAMD, corednsAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	appAMD, appAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, masterAddr, "library/pause", "3.10.2", pauseAMD)
	pushTestImageToRegistry(t, masterAddr, "coredns/coredns", "v1.14.2", corednsAMD)
	pushTestImageToRegistry(t, masterAddr, "custom/app", "v1", appAMD)

	// Step 2: Prepare incoming arm64 rootfs registry dir for heterogeneous scale-up.
	armAddr, closeARM, err := startLocalRegistry(ctx, armDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(armDir) failed: %v", err)
	}
	pauseARM, pauseARMDigest := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	corednsARM, corednsARMDigest := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, armAddr, "library/pause", "3.10.2", pauseARM)
	pushTestImageToRegistry(t, armAddr, "coredns/coredns", "v1.14.2", corednsARM)
	closeARM()

	// Step 3: Incrementally merge arm64Dir into existing master0 registry!
	if err := syncMergedViaHTTP(ctx, masterAddr, armDir); err != nil {
		t.Fatalf("incremental syncMergedViaHTTP failed: %v", err)
	}

	// Verify pause:3.10.2 & coredns:v1.14.2 now resolve BOTH pre-existing amd64 and new arm64 digests!
	for _, tc := range []struct {
		repo      string
		tag       string
		amdDigest v1.Hash
		armDigest v1.Hash
	}{
		{"library/pause", "3.10.2", pauseAMDDigest, pauseARMDigest},
		{"coredns/coredns", "v1.14.2", corednsAMDDigest, corednsARMDigest},
	} {
		ref, err := name.NewTag(fmt.Sprintf("%s/%s:%s", masterAddr, tc.repo, tc.tag), name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := remote.Index(ref)
		if err != nil {
			t.Fatalf("remote.Index(%s:%s) failed: %v", tc.repo, tc.tag, err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			t.Fatal(err)
		}
		if len(im.Manifests) != 2 {
			t.Fatalf("%s:%s expected 2 platform manifests, got %d", tc.repo, tc.tag, len(im.Manifests))
		}
		gotAMD, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
		if err != nil {
			t.Fatalf("pull amd64 %s:%s failed: %v", tc.repo, tc.tag, err)
		}
		if d, _ := gotAMD.Digest(); d != tc.amdDigest {
			t.Fatalf("%s:%s amd64 digest = %s, want %s", tc.repo, tc.tag, d, tc.amdDigest)
		}
		gotARM, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "arm64"}))
		if err != nil {
			t.Fatalf("pull arm64 %s:%s failed: %v", tc.repo, tc.tag, err)
		}
		if d, _ := gotARM.Digest(); d != tc.armDigest {
			t.Fatalf("%s:%s arm64 digest = %s, want %s", tc.repo, tc.tag, d, tc.armDigest)
		}
	}

	// Verify existing unrelated tag on master0 was untouched.
	appRef, _ := name.NewTag(fmt.Sprintf("%s/custom/app:v1", masterAddr), name.Insecure)
	appDesc, err := remote.Get(appRef)
	if err != nil {
		t.Fatalf("remote.Get(custom/app:v1) failed: %v", err)
	}
	if appDesc.Digest != appAMDDigest {
		t.Fatalf("custom/app:v1 digest changed: got %s, want %s", appDesc.Digest, appAMDDigest)
	}

	// Step 4: Re-running syncMergedViaHTTP is idempotent.
	pauseRef, _ := name.NewTag(fmt.Sprintf("%s/library/pause:3.10.2", masterAddr), name.Insecure)
	beforeIdx, err := remote.Get(pauseRef)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncMergedViaHTTP(ctx, masterAddr, armDir); err != nil {
		t.Fatalf("idempotent syncMergedViaHTTP failed: %v", err)
	}
	afterIdx, err := remote.Get(pauseRef)
	if err != nil {
		t.Fatal(err)
	}
	if beforeIdx.Digest != afterIdx.Digest {
		t.Fatalf("expected idempotent index digest %s, got %s", beforeIdx.Digest, afterIdx.Digest)
	}
}

func TestMergeMultiArchRegistrySkipsNonImageDescriptors(t *testing.T) {
	ctx := context.Background()

	amdDir := t.TempDir()
	armDir := t.TempDir()
	targetDir := t.TempDir()

	// Build an OCI index containing a valid amd64 image plus non-image / nested descriptors:
	// 1. attestation with Platform {OS: "unknown", Architecture: "unknown"}
	// 2. artifact with Platform == nil
	// 3. nested OCI image index (MediaType.IsIndex() == true)
	amdImg, amdDigest := buildPlatformTestImage(t, "amd64", types.OCIManifestSchema1)
	unknownAtt, _ := buildPlatformTestImage(t, "amd64", types.OCIManifestSchema1)
	nilPlatArtifact, _ := buildPlatformTestImage(t, "amd64", types.OCIManifestSchema1)
	nestedChildImg, _ := buildPlatformTestImage(t, "amd64", types.OCIManifestSchema1)
	nestedIdx := mutate.AppendManifests(
		mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
		mutate.IndexAddendum{
			Add: nestedChildImg,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
			},
		},
	)

	noisyIndex := mutate.AppendManifests(
		mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
		mutate.IndexAddendum{
			Add: amdImg,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
			},
		},
		mutate.IndexAddendum{
			Add: unknownAtt,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
				Annotations: map[string]string{
					"vnd.docker.reference.type": "attestation-manifest",
				},
			},
		},
		mutate.IndexAddendum{
			Add: nilPlatArtifact,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  nil,
			},
		},
		mutate.IndexAddendum{
			Add: nestedIdx,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIImageIndex,
			},
		},
	)

	amdAddr, closeAMD, err := startLocalRegistry(ctx, amdDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(amdDir) failed: %v", err)
	}
	amdRef, err := name.NewTag(fmt.Sprintf("%s/library/app:v1", amdAddr), name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(amdRef, noisyIndex); err != nil {
		t.Fatalf("remote.WriteIndex(noisyIndex) failed: %v", err)
	}
	closeAMD()

	armAddr, closeARM, err := startLocalRegistry(ctx, armDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(armDir) failed: %v", err)
	}
	armImg, armDigest := buildPlatformTestImage(t, "arm64", types.OCIManifestSchema1)
	pushTestImageToRegistry(t, armAddr, "library/app", "v1", armImg)
	closeARM()

	if err := mergeRegistryDirsToDir(ctx, []string{amdDir, armDir}, targetDir); err != nil {
		t.Fatalf("mergeRegistryDirsToDir should skip unknown/nil-platform/nested-index descriptors, got error: %v", err)
	}

	targetAddr, closeTarget, err := startLocalRegistry(ctx, targetDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(targetDir) failed: %v", err)
	}
	defer closeTarget()

	mergedRef, err := name.NewTag(fmt.Sprintf("%s/library/app:v1", targetAddr), name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := remote.Index(mergedRef)
	if err != nil {
		t.Fatalf("remote.Index(merged) failed: %v", err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Manifests) != 2 {
		t.Fatalf("expected 2 valid platform manifests after skipping non-image descriptors, got %d", len(im.Manifests))
	}

	gotAMD, err := remote.Image(mergedRef, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil {
		t.Fatalf("pull amd64 failed: %v", err)
	}
	if d, _ := gotAMD.Digest(); d != amdDigest {
		t.Fatalf("amd64 digest = %s, want %s", d, amdDigest)
	}
	gotARM, err := remote.Image(mergedRef, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "arm64"}))
	if err != nil {
		t.Fatalf("pull arm64 failed: %v", err)
	}
	if d, _ := gotARM.Digest(); d != armDigest {
		t.Fatalf("arm64 digest = %s, want %s", d, armDigest)
	}
}

type mockSyncExecer struct {
	exec.Interface
	probeOutput string
	probeErr    error
	serveErr    error
	copyCalls   atomic.Int32
}

func (m *mockSyncExecer) Cmd(_ string, command string) ([]byte, error) {
	if strings.Contains(command, "registry serve filesystem") && strings.Contains(command, "--help") {
		if m.probeErr != nil {
			return nil, m.probeErr
		}
		return []byte(m.probeOutput), nil
	}
	return []byte(""), nil
}

func (m *mockSyncExecer) CmdAsyncWithContext(_ context.Context, _ string, _ ...string) error {
	return m.serveErr
}

func (m *mockSyncExecer) Copy(_ string, _, _ string) error {
	m.copyCalls.Add(1)
	return nil
}

func TestSyncMergeModeFailsClosedOnSSHFallback(t *testing.T) {
	ctx := context.Background()

	mountPoint := t.TempDir()
	regDir := filepath.Join(mountPoint, constants.RegistryDirName)
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcAddr, closeSrc, err := startLocalRegistry(ctx, regDir)
	if err != nil {
		t.Fatalf("startLocalRegistry failed: %v", err)
	}
	img, _ := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, srcAddr, "library/pause", "3.10.2", img)
	closeSrc()

	mounts := []v2.MountImage{
		{
			Name:       "rootfs-arm64",
			Type:       v2.RootfsImage,
			Arch:       "arm64",
			MountPoint: mountPoint,
		},
	}

	t.Run("probe_unavailable_fails_closed", func(t *testing.T) {
		ex := &mockSyncExecer{
			probeOutput: "",
		}
		syncer := NewWithMerge(testPathResolver{}, ex, mounts)
		err := syncer.Sync(ctx, "127.0.0.2:22")
		if err == nil {
			t.Fatalf("expected fail-closed error when sealctl registry serve is unavailable in merge mode, got nil")
		}
		for _, want := range []string{"5050", "sealctl registry serve filesystem", "overwriting"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing expected substring %q", err.Error(), want)
			}
		}
		if ex.copyCalls.Load() != 0 {
			t.Fatalf("expected 0 SSH copy calls in fail-closed merge mode, got %d", ex.copyCalls.Load())
		}
	})

	t.Run("temporary_port_unreachable_fails_closed", func(t *testing.T) {
		ex := &mockSyncExecer{
			probeOutput: "--port",
			serveErr:    errors.New("bind failed"),
		}
		syncer := NewWithMerge(testPathResolver{}, ex, mounts)
		err := syncer.Sync(ctx, "127.0.0.2:22")
		if err == nil {
			t.Fatalf("expected fail-closed error when remote temporary registry port 5050 is unreachable in merge mode, got nil")
		}
		for _, want := range []string{"5050", "sealctl registry serve filesystem", "overwriting"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing expected substring %q", err.Error(), want)
			}
		}
		if ex.copyCalls.Load() != 0 {
			t.Fatalf("expected 0 SSH copy calls in fail-closed merge mode, got %d", ex.copyCalls.Load())
		}
	})
}

func TestNewWithMergeUpgradesSingleArchMaster0CalicoToMultiArchManifestList(t *testing.T) {
	ctx := context.Background()

	// Step 1: Pre-populate master0 registry with single-arch amd64 calico/node & calico/cni
	// (simulating the exact pre-existing state before re-running multi-arch AppImage install).
	masterDir := t.TempDir()
	masterAddr, closeMaster, err := startLocalRegistry(ctx, masterDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(masterDir) failed: %v", err)
	}
	defer closeMaster()

	_, masterPort, err := net.SplitHostPort(masterAddr)
	if err != nil {
		t.Fatalf("SplitHostPort(%s) failed: %v", masterAddr, err)
	}

	calicoNodeAMD, calicoNodeAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	calicoCNIAMD, calicoCNIAMDDigest := buildPlatformTestImage(t, "amd64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, masterAddr, "calico/node", "v3.27.4", calicoNodeAMD)
	pushTestImageToRegistry(t, masterAddr, "calico/cni", "v3.27.4", calicoCNIAMD)

	// Step 2: Prepare local dual-arch AppImage mounts (amd64 + arm64 registry/ dirs).
	amdMountPoint := t.TempDir()
	amdRegDir := filepath.Join(amdMountPoint, constants.RegistryDirName)
	if err := os.MkdirAll(amdRegDir, 0o755); err != nil {
		t.Fatal(err)
	}
	amdSrcAddr, closeAMDSrc, err := startLocalRegistry(ctx, amdRegDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(amdRegDir) failed: %v", err)
	}
	pushTestImageToRegistry(t, amdSrcAddr, "calico/node", "v3.27.4", calicoNodeAMD)
	pushTestImageToRegistry(t, amdSrcAddr, "calico/cni", "v3.27.4", calicoCNIAMD)
	closeAMDSrc()

	armMountPoint := t.TempDir()
	armRegDir := filepath.Join(armMountPoint, constants.RegistryDirName)
	if err := os.MkdirAll(armRegDir, 0o755); err != nil {
		t.Fatal(err)
	}
	armSrcAddr, closeARMSrc, err := startLocalRegistry(ctx, armRegDir)
	if err != nil {
		t.Fatalf("startLocalRegistry(armRegDir) failed: %v", err)
	}
	calicoNodeARM, calicoNodeARMDigest := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	calicoCNIARM, calicoCNIARMDigest := buildPlatformTestImage(t, "arm64", types.DockerManifestSchema2)
	pushTestImageToRegistry(t, armSrcAddr, "calico/node", "v3.27.4", calicoNodeARM)
	pushTestImageToRegistry(t, armSrcAddr, "calico/cni", "v3.27.4", calicoCNIARM)
	closeARMSrc()

	mounts := []v2.MountImage{
		{
			Name:       "calico-amd64",
			Type:       v2.AppImage,
			ImageName:  "uhub.service.ucloud.cn/umirror/calico:v3.27.4",
			Arch:       "amd64",
			MountPoint: amdMountPoint,
		},
		{
			Name:       "calico-arm64",
			Type:       v2.AppImage,
			ImageName:  "uhub.service.ucloud.cn/umirror/calico:v3.27.4",
			Arch:       "arm64",
			MountPoint: armMountPoint,
		},
	}

	// Step 3: Run NewWithMerge(...).Sync(...) targeting the live master0 HTTP registry.
	syncer := NewWithMerge(testPathResolver{}, &mockSyncExecer{}, mounts)
	syncer.(*impl).temporaryPort = masterPort
	if err := syncer.Sync(ctx, "127.0.0.1:22"); err != nil {
		t.Fatalf("NewWithMerge.Sync failed: %v", err)
	}

	// Step 4: Verify calico/node:v3.27.4 and calico/cni:v3.27.4 on master0 are now
	// standard Docker Manifest Lists containing BOTH linux/amd64 and linux/arm64.
	for _, tc := range []struct {
		repo      string
		amdDigest v1.Hash
		armDigest v1.Hash
	}{
		{"calico/node", calicoNodeAMDDigest, calicoNodeARMDigest},
		{"calico/cni", calicoCNIAMDDigest, calicoCNIARMDigest},
	} {
		ref, err := name.NewTag(fmt.Sprintf("%s/%s:v3.27.4", masterAddr, tc.repo), name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := remote.Index(ref)
		if err != nil {
			t.Fatalf("remote.Index(%s) failed: %v", tc.repo, err)
		}
		mt, err := idx.MediaType()
		if err != nil {
			t.Fatal(err)
		}
		if mt != types.DockerManifestList {
			t.Fatalf("%s expected DockerManifestList, got %s", tc.repo, mt)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			t.Fatal(err)
		}
		if len(im.Manifests) != 2 {
			t.Fatalf("%s expected 2 platform manifests, got %d", tc.repo, len(im.Manifests))
		}
		gotAMD, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
		if err != nil {
			t.Fatalf("remote.Image(%s, amd64) failed: %v", tc.repo, err)
		}
		if d, _ := gotAMD.Digest(); d != tc.amdDigest {
			t.Fatalf("%s amd64 digest = %s, want %s", tc.repo, d, tc.amdDigest)
		}
		gotARM, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "arm64"}))
		if err != nil {
			t.Fatalf("remote.Image(%s, arm64) failed: %v", tc.repo, err)
		}
		if d, _ := gotARM.Digest(); d != tc.armDigest {
			t.Fatalf("%s arm64 digest = %s, want %s", tc.repo, d, tc.armDigest)
		}
	}
}
