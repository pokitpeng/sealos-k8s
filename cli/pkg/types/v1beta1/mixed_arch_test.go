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

package v1beta1

import (
	"runtime"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestMountImageArchHelpersAndDeepCopy(t *testing.T) {
	amd := MountImage{
		Name:       "ctr-amd64",
		Type:       RootfsImage,
		ImageName:  "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
		Arch:       "amd64",
		MountPoint: "/mnt/amd64",
	}
	arm := MountImage{
		Name:       "ctr-arm64",
		Type:       RootfsImage,
		ImageName:  "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
		Arch:       "arm64",
		MountPoint: "/mnt/arm64",
	}
	legacy := MountImage{
		Name:       "ctr-legacy",
		Type:       RootfsImage,
		ImageName:  "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
		MountPoint: "/mnt/legacy",
	}

	if amd.EffectiveArch() != "amd64" {
		t.Fatalf("expected EffectiveArch amd64, got %q", amd.EffectiveArch())
	}
	if arm.EffectiveArch() != "arm64" {
		t.Fatalf("expected EffectiveArch arm64, got %q", arm.EffectiveArch())
	}
	if legacy.EffectiveArch() != runtime.GOARCH {
		t.Fatalf("expected legacy EffectiveArch %q, got %q", runtime.GOARCH, legacy.EffectiveArch())
	}

	if !amd.MatchesArch("amd64") || !amd.MatchesArch("x86_64") || amd.MatchesArch("arm64") {
		t.Fatalf("unexpected amd64 MatchesArch behavior")
	}
	if !arm.MatchesArch("arm64") || !arm.MatchesArch("aarch64") || arm.MatchesArch("amd64") {
		t.Fatalf("unexpected arm64 MatchesArch behavior")
	}
	if !legacy.MatchesArch("amd64") || !legacy.MatchesArch("arm64") {
		t.Fatalf("legacy mount with empty Arch must match any arch")
	}

	copied := arm.DeepCopy()
	if copied.Arch != "arm64" {
		t.Fatalf("DeepCopy lost Arch field: got %q", copied.Arch)
	}
	copied.Arch = "amd64"
	if arm.Arch != "arm64" {
		t.Fatalf("modifying DeepCopy mutated original")
	}

	raw, err := yaml.Marshal(&arm)
	if err != nil {
		t.Fatalf("marshal MountImage failed: %v", err)
	}
	var decoded MountImage
	if err := yaml.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal MountImage failed: %v", err)
	}
	if decoded.Arch != "arm64" {
		t.Fatalf("YAML roundtrip lost Arch: got %q", decoded.Arch)
	}
}

func TestReplaceRootfsImagePreservesMixedArchCoexistence(t *testing.T) {
	cluster := &Cluster{}
	cluster.Spec.Image = []string{
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
		"example/patch:v1",
	}
	cluster.Status.Mounts = []MountImage{
		{
			Name:      "ctr-amd64",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "amd64",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.36.8"},
		},
		{
			Name:      "ctr-arm64",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "arm64",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.36.8"},
		},
		{
			Name:      "patch-amd64",
			Type:      PatchImage,
			ImageName: "example/patch:v1",
			Arch:      "amd64",
		},
		{
			Name:      "patch-arm64",
			Type:      PatchImage,
			ImageName: "example/patch:v1",
			Arch:      "arm64",
		},
	}

	cluster.ReplaceRootfsImage()

	if len(cluster.Status.Mounts) != 4 {
		t.Fatalf("expected all 4 mixed-arch mounts preserved, got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
	}
	if len(cluster.Spec.Image) != 2 {
		t.Fatalf("expected Spec.Image untouched, got %v", cluster.Spec.Image)
	}
	if got := cluster.GetRootfsImageByArch("amd64"); got == nil || got.Name != "ctr-amd64" {
		t.Fatalf("GetRootfsImageByArch(amd64) = %+v", got)
	}
	if got := cluster.GetRootfsImageByArch("arm64"); got == nil || got.Name != "ctr-arm64" {
		t.Fatalf("GetRootfsImageByArch(arm64) = %+v", got)
	}
}

func TestReplaceRootfsImageUpgradesEachArchIndependently(t *testing.T) {
	cluster := &Cluster{}
	cluster.Spec.Image = []string{
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
	}
	cluster.Status.Mounts = []MountImage{
		{
			Name:      "old-amd64",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
			Arch:      "amd64",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.35.12"},
		},
		{
			Name:      "old-arm64",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
			Arch:      "arm64",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.35.12"},
		},
		{
			Name:      "new-amd64",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "amd64",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.36.8"},
		},
		{
			Name:      "new-arm64",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "arm64",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.36.8"},
		},
	}

	cluster.ReplaceRootfsImage()

	if len(cluster.Status.Mounts) != 2 {
		t.Fatalf("expected 2 upgraded mounts (amd64 + arm64), got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
	}
	if cluster.GetRootfsImageByArch("amd64").ImageName != "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8" {
		t.Fatalf("amd64 rootfs not upgraded")
	}
	if cluster.GetRootfsImageByArch("arm64").ImageName != "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8" {
		t.Fatalf("arm64 rootfs not upgraded")
	}
	if len(cluster.Spec.Image) != 1 || cluster.Spec.Image[0] != "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8" {
		t.Fatalf("expected old image removed from Spec.Image, got %v", cluster.Spec.Image)
	}
}

func TestReplaceRootfsImageUpgradesLegacyEmptyArchToExplicitArch(t *testing.T) {
	cluster := &Cluster{}
	cluster.Spec.Image = []string{
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13",
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
	}
	cluster.Status.Mounts = []MountImage{
		{
			Name:      "legacy-old",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13",
			Arch:      "",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.34.13"},
		},
		{
			Name:      "explicit-new",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
			Arch:      runtime.GOARCH,
			Labels:    map[string]string{ImageKubeVersionKey: "v1.35.12"},
		},
	}

	cluster.ReplaceRootfsImage()

	if len(cluster.Status.Mounts) != 1 || cluster.Status.Mounts[0].Name != "explicit-new" {
		t.Fatalf("expected legacy empty-arch mount replaced by explicit %s mount, got %+v", runtime.GOARCH, cluster.Status.Mounts)
	}
	if len(cluster.Spec.Image) != 1 || cluster.Spec.Image[0] != "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12" {
		t.Fatalf("expected old image removed from Spec.Image, got %v", cluster.Spec.Image)
	}
}

func TestReplaceRootfsImageLegacyEmptyArchCrossArchOperator(t *testing.T) {
	// Explicitly test a cluster architecture different from runtime.GOARCH
	// (e.g., upgrading an arm64 legacy cluster from an amd64 operator host, or vice versa).
	nonHostArch := "arm64"
	if runtime.GOARCH == "arm64" {
		nonHostArch = "amd64"
	}

	cluster := &Cluster{}
	cluster.Spec.Image = []string{
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13",
		"ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
	}
	cluster.Status.Mounts = []MountImage{
		{
			Name:      "legacy-old",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13",
			Arch:      "",
			Labels:    map[string]string{ImageKubeVersionKey: "v1.34.13"},
		},
		{
			Name:      "explicit-new-non-host",
			Type:      RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12",
			Arch:      nonHostArch,
			Labels:    map[string]string{ImageKubeVersionKey: "v1.35.12"},
		},
	}

	cluster.ReplaceRootfsImage()

	if len(cluster.Status.Mounts) != 1 || cluster.Status.Mounts[0].Name != "explicit-new-non-host" || cluster.Status.Mounts[0].Arch != nonHostArch {
		t.Fatalf("expected legacy empty-arch mount folded into sole explicit arch %s and replaced, got %+v", nonHostArch, cluster.Status.Mounts)
	}
	if len(cluster.Spec.Image) != 1 || cluster.Spec.Image[0] != "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12" {
		t.Fatalf("expected old image removed from Spec.Image, got %v", cluster.Spec.Image)
	}
}

func TestSelectAppMountsForArch(t *testing.T) {
	mounts := []MountImage{
		{Name: "rootfs-amd64", Type: RootfsImage, ImageName: "k8s:v1.36.8", Arch: "amd64"},
		{Name: "calico-amd64", Type: AppImage, ImageName: "calico:v3.27.4", Arch: "amd64"},
		{Name: "calico-arm64", Type: AppImage, ImageName: "calico:v3.27.4", Arch: "arm64"},
		{Name: "openebs-amd64", Type: AppImage, ImageName: "openebs:v4.0", Arch: "amd64"},
		{Name: "legacy-helm", Type: AppImage, ImageName: "helm:v3.16", Arch: ""},
		{Name: "legacy-helm-arm64", Type: AppImage, ImageName: "helm:v3.16", Arch: "arm64"},
	}

	gotAMD := SelectAppMountsForArch(mounts, "amd64")
	if len(gotAMD) != 3 {
		t.Fatalf("expected 3 app mounts for amd64, got %d: %+v", len(gotAMD), gotAMD)
	}
	if gotAMD[0].Name != "calico-amd64" || gotAMD[1].Name != "openebs-amd64" || gotAMD[2].Name != "legacy-helm" {
		t.Fatalf("unexpected amd64 app selection: %+v", gotAMD)
	}

	gotARM := SelectAppMountsForArch(mounts, "arm64")
	if len(gotARM) != 3 {
		t.Fatalf("expected 3 app mounts for arm64, got %d: %+v", len(gotARM), gotARM)
	}
	if gotARM[0].Name != "calico-arm64" || gotARM[1].Name != "openebs-amd64" || gotARM[2].Name != "legacy-helm-arm64" {
		t.Fatalf("unexpected arm64 app selection: %+v", gotARM)
	}
}
