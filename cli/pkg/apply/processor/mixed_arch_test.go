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

package processor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	containerbuildah "github.com/containers/buildah"
	ociv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/pflag"

	"github.com/labring/sealos/pkg/buildah"
	"github.com/labring/sealos/pkg/clusterfile"
	"github.com/labring/sealos/pkg/exec"
	pkgRuntime "github.com/labring/sealos/pkg/runtime"
	k8stypes "github.com/labring/sealos/pkg/runtime/kubernetes/types"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

type stubExecer struct {
	exec.Interface
	mu     sync.Mutex
	archBy map[string]string
	errBy  map[string]error
	calls  map[string]int
}

func (s *stubExecer) Cmd(host string, command string) ([]byte, error) {
	s.mu.Lock()
	if s.calls == nil {
		s.calls = make(map[string]int)
	}
	s.calls[host]++
	s.mu.Unlock()
	if command != "uname -m" {
		return nil, fmt.Errorf("unexpected command %q", command)
	}
	if err := s.errBy[host]; err != nil {
		return nil, err
	}
	return []byte(s.archBy[host] + "\n"), nil
}

func TestDetectHostsArch(t *testing.T) {
	ex := &stubExecer{
		archBy: map[string]string{
			"10.0.0.1:22": "x86_64",
			"10.0.0.2:22": "aarch64",
			"10.0.0.3:22": "arm64",
		},
	}

	hostArch, archs, err := DetectHostsArch(ex, []string{"10.0.0.1:22", "10.0.0.2:22", "10.0.0.3:22", "10.0.0.1:22"})
	if err != nil {
		t.Fatalf("DetectHostsArch failed: %v", err)
	}
	wantMap := map[string]string{
		"10.0.0.1:22": "amd64",
		"10.0.0.2:22": "arm64",
		"10.0.0.3:22": "arm64",
	}
	if !reflect.DeepEqual(hostArch, wantMap) {
		t.Fatalf("hostArch = %+v, want %+v", hostArch, wantMap)
	}
	if !reflect.DeepEqual(archs, []string{"amd64", "arm64"}) {
		t.Fatalf("archs = %v, want [amd64 arm64]", archs)
	}
	if ex.calls["10.0.0.1:22"] != 1 {
		t.Fatalf("expected duplicate host to be probed once, got %d", ex.calls["10.0.0.1:22"])
	}

	// Unsupported arch returns a clear error.
	badEx := &stubExecer{archBy: map[string]string{"10.0.0.9:22": "s390x"}}
	if _, _, err := DetectHostsArch(badEx, []string{"10.0.0.9:22"}); err == nil || !strings.Contains(err.Error(), "s390x") {
		t.Fatalf("expected unsupported arch error, got %v", err)
	}

	// SSH error propagates with host info.
	errEx := &stubExecer{errBy: map[string]error{"10.0.0.8:22": errors.New("connection refused")}}
	if _, _, err := DetectHostsArch(errEx, []string{"10.0.0.8:22"}); err == nil || !strings.Contains(err.Error(), "10.0.0.8:22") {
		t.Fatalf("expected wrapped SSH error, got %v", err)
	}
}

func TestGetIndexOfContainerInMountsByArch(t *testing.T) {
	mounts := []v2.MountImage{
		{Name: "ctr-amd64", ImageName: "k8s:v1.36.8", Arch: "amd64"},
		{Name: "ctr-arm64", ImageName: "k8s:v1.36.8", Arch: "arm64"},
	}
	if idx := getIndexOfContainerInMounts(mounts, "k8s:v1.36.8", "amd64"); idx != 0 {
		t.Fatalf("expected index 0 for amd64, got %d", idx)
	}
	if idx := getIndexOfContainerInMounts(mounts, "k8s:v1.36.8", "arm64"); idx != 1 {
		t.Fatalf("expected index 1 for arm64, got %d", idx)
	}

	legacyMounts := []v2.MountImage{
		{Name: "ctr-legacy", ImageName: "k8s:v1.36.8", Arch: ""},
	}
	if idx := getIndexOfContainerInMounts(legacyMounts, "k8s:v1.36.8", runtime.GOARCH); idx != 0 {
		t.Fatalf("expected legacy mount to match runtime.GOARCH (%s), got %d", runtime.GOARCH, idx)
	}
	otherArch := "arm64"
	if runtime.GOARCH == "arm64" {
		otherArch = "amd64"
	}
	if idx := getIndexOfContainerInMounts(legacyMounts, "k8s:v1.36.8", otherArch); idx != -1 {
		t.Fatalf("expected legacy mount NOT to match non-host arch %s, got %d", otherArch, idx)
	}
}

type multiArchMockBuildah struct {
	buildah.Interface
	digestByImgArch map[string]string // "<imgName>|<arch>" -> "<repo>@sha256:..."
	resolveErr      map[string]error
	pulledRefs      []string
	pulledArchs     []string
	createdRefs     []string
	createdArchs    []string
}

func extractArchFromOpts(opts []buildah.FlagSetter) string {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.String("os", "", "")
	fs.String("arch", "", "")
	fs.String("variant", "", "")
	fs.String("policy", "", "")
	for _, fn := range opts {
		_ = fn(fs)
	}
	v, _ := fs.GetString("arch")
	return v
}

func (m *multiArchMockBuildah) ResolveImageForPlatform(imageName string, pf ociv1.Platform) (string, error) {
	key := imageName + "|" + v2.NormalizeArch(pf.Architecture)
	if err := m.resolveErr[key]; err != nil {
		return "", err
	}
	if ref, ok := m.digestByImgArch[key]; ok {
		return ref, nil
	}
	return "", fmt.Errorf("image %q missing platform linux/%s", imageName, pf.Architecture)
}

func (m *multiArchMockBuildah) InspectImage(name string, _ ...string) (*buildah.InspectOutput, error) {
	arch := "amd64"
	if strings.Contains(name, "arm64") {
		arch = "arm64"
	}
	imageType := v2.RootfsImage
	labels := map[string]string{
		v2.ImageTypeKeys[0]:    string(imageType),
		v2.ImageVersionKeys[0]: v2.ImageVersionList[0],
		v2.ImageKubeVersionKey: "v1.36.8",
	}
	if strings.Contains(name, "patch") {
		labels[v2.ImageTypeKeys[0]] = string(v2.PatchImage)
	}
	if strings.Contains(name, "calico") {
		labels[v2.ImageTypeKeys[0]] = string(v2.AppImage)
	}
	return &buildah.InspectOutput{
		OCIv1: &ociv1.Image{
			Platform: ociv1.Platform{OS: "linux", Architecture: arch},
			Config: ociv1.ImageConfig{
				Labels: labels,
				Env:    []string{"ARCH_MARKER=" + arch},
			},
		},
	}, nil
}

func (m *multiArchMockBuildah) Pull(imageNames []string, opts ...buildah.FlagSetter) error {
	m.pulledRefs = append(m.pulledRefs, imageNames...)
	m.pulledArchs = append(m.pulledArchs, extractArchFromOpts(opts))
	return nil
}

func (m *multiArchMockBuildah) Create(name, image string, opts ...buildah.FlagSetter) (containerbuildah.BuilderInfo, error) {
	arch := extractArchFromOpts(opts)
	m.createdRefs = append(m.createdRefs, image)
	m.createdArchs = append(m.createdArchs, arch)
	mp := "/mnt/" + name
	if arch != "" {
		mp = "/mnt/" + arch + "/" + name
	}
	return containerbuildah.BuilderInfo{
		Container:  name,
		MountPoint: mp,
	}, nil
}

func TestMountClusterImagesMultiArchByDigest(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	patchImg := "example.com/patch:v1"
	appImg := "example.com/calico:v3.29.0"

	k8sAMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:aaaa0000amd64"
	k8sARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:bbbb0000arm64"
	patchAMD := "example.com/patch@sha256:cccc0000amd64"
	patchARM := "example.com/patch@sha256:dddd0000arm64"

	mock := &multiArchMockBuildah{
		digestByImgArch: map[string]string{
			k8sImg + "|amd64":   k8sAMD,
			k8sImg + "|arm64":   k8sARM,
			patchImg + "|amd64": patchAMD,
			patchImg + "|arm64": patchARM,
		},
	}

	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Image: v2.ImageList{k8sImg, patchImg, appImg},
		},
	}

	if err := MountClusterImages(mock, cluster, false, "arm64", "amd64"); err != nil {
		t.Fatalf("MountClusterImages failed: %v", err)
	}

	// Pull & Create must use immutable digest refs for rootfs & patch, and tag once for app.
	wantRefs := []string{k8sAMD, k8sARM, patchAMD, patchARM, appImg}
	if !reflect.DeepEqual(mock.pulledRefs, wantRefs) {
		t.Fatalf("pulledRefs = %v, want %v", mock.pulledRefs, wantRefs)
	}
	if !reflect.DeepEqual(mock.createdRefs, wantRefs) {
		t.Fatalf("createdRefs = %v, want %v", mock.createdRefs, wantRefs)
	}
	wantArchs := []string{"amd64", "arm64", "amd64", "arm64", ""}
	if !reflect.DeepEqual(mock.createdArchs, wantArchs) {
		t.Fatalf("createdArchs = %v, want %v", mock.createdArchs, wantArchs)
	}

	// Status.Mounts must keep logical ImageName and distinct Arch + container Name.
	if len(cluster.Status.Mounts) != 5 {
		t.Fatalf("expected 5 mounts (2 rootfs + 2 patch + 1 app), got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
	}
	if cluster.Status.Mounts[0].ImageName != k8sImg || cluster.Status.Mounts[0].Arch != "amd64" {
		t.Fatalf("unexpected mount[0]: %+v", cluster.Status.Mounts[0])
	}
	if cluster.Status.Mounts[1].ImageName != k8sImg || cluster.Status.Mounts[1].Arch != "arm64" {
		t.Fatalf("unexpected mount[1]: %+v", cluster.Status.Mounts[1])
	}
	if cluster.Status.Mounts[0].Name == cluster.Status.Mounts[1].Name {
		t.Fatalf("amd64 and arm64 rootfs mounts must use distinct container names")
	}
	if cluster.Status.Mounts[4].ImageName != appImg || cluster.Status.Mounts[4].Arch != "" {
		t.Fatalf("app image should be mounted once with empty arch, got %+v", cluster.Status.Mounts[4])
	}
}

func TestScaleProcessorHeterogeneousScaleUp(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	k8sAMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:aaaa0000amd64"
	k8sARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:bbbb0000arm64"

	mock := &multiArchMockBuildah{
		digestByImgArch: map[string]string{
			k8sImg + "|amd64": k8sAMD,
			k8sImg + "|arm64": k8sARM,
		},
	}

	// Start with an existing all-amd64 cluster (legacy empty Arch to also test migration!).
	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Image: v2.ImageList{k8sImg},
			Hosts: []v2.Host{
				{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
			},
		},
		Status: v2.ClusterStatus{
			Mounts: []v2.MountImage{
				{
					Name:       "existing-amd64-ctr",
					Type:       v2.RootfsImage,
					ImageName:  k8sImg,
					Arch:       "", // legacy single-arch mount
					MountPoint: "/mnt/amd64",
					Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
				},
			},
		},
	}

	var mirroredMounts []v2.MountImage
	sp := &ScaleProcessor{
		maintenanceContext: context.Background(),
		Buildah:            mock,
		NodesToJoin:        []string{"10.0.0.2:22"},
		IsScaleUp:          true,
		detectHostsArchFn: func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
			m := make(map[string]string, len(hosts))
			for _, h := range hosts {
				if h == "10.0.0.1:22" {
					m[h] = "amd64"
				} else {
					m[h] = "arm64"
				}
			}
			return m, []string{"amd64", "arm64"}, nil
		},
		mirrorRegistryFn: func(_ *v2.Cluster, mounts []v2.MountImage) error {
			mirroredMounts = append(mirroredMounts, mounts...)
			return nil
		},
	}

	// Verify pipeline includes MirrorRegistry between MountRootfs and Bootstrap.
	pipeline, err := sp.GetPipeLine()
	if err != nil {
		t.Fatalf("GetPipeLine failed: %v", err)
	}
	if len(pipeline) != 9 {
		t.Fatalf("expected 9 steps in IsScaleUp pipeline (with MirrorRegistry), got %d", len(pipeline))
	}

	if err := sp.prepareScaleUpMounts(cluster); err != nil {
		t.Fatalf("prepareScaleUpMounts failed: %v", err)
	}
	if !sp.needMirrorRegistry {
		t.Fatalf("expected needMirrorRegistry=true when introducing arm64 node")
	}
	if len(cluster.Status.Mounts) != 2 {
		t.Fatalf("expected 2 rootfs mounts (amd64 + arm64), got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
	}
	if cluster.GetRootfsImageByArch("amd64") == nil || cluster.GetRootfsImageByArch("arm64") == nil {
		t.Fatalf("expected both amd64 and arm64 rootfs mounts present: %+v", cluster.Status.Mounts)
	}

	// sortAndFilterNoneApplicationMounts must retain BOTH architectures.
	nonAppMounts, err := sortAndFilterNoneApplicationMounts(cluster)
	if err != nil {
		t.Fatalf("sortAndFilterNoneApplicationMounts failed: %v", err)
	}
	if len(nonAppMounts) != 2 {
		t.Fatalf("expected 2 non-app mounts for MountRootfs, got %d", len(nonAppMounts))
	}

	if err := sp.MirrorRegistry(cluster); err != nil {
		t.Fatalf("MirrorRegistry failed: %v", err)
	}
	if len(mirroredMounts) != 2 {
		t.Fatalf("expected MirrorRegistry to receive both arch mounts, got %d", len(mirroredMounts))
	}
}

func TestScaleProcessorHomogeneousScaleUpSkipsMirrorRegistry(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	mock := &multiArchMockBuildah{
		digestByImgArch: map[string]string{
			k8sImg + "|amd64": "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:aaaa0000amd64",
		},
	}

	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Image: v2.ImageList{k8sImg},
			Hosts: []v2.Host{
				{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
			},
		},
		Status: v2.ClusterStatus{
			Mounts: []v2.MountImage{
				{
					Name:       "existing-amd64-ctr",
					Type:       v2.RootfsImage,
					ImageName:  k8sImg,
					Arch:       "amd64",
					MountPoint: "/mnt/amd64",
					Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
				},
			},
		},
	}

	mirrorCalled := false
	sp := &ScaleProcessor{
		maintenanceContext: context.Background(),
		Buildah:            mock,
		NodesToJoin:        []string{"10.0.0.2:22"},
		IsScaleUp:          true,
		detectHostsArchFn: func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
			return map[string]string{"10.0.0.2:22": "amd64"}, []string{"amd64"}, nil
		},
		mirrorRegistryFn: func(_ *v2.Cluster, _ []v2.MountImage) error {
			mirrorCalled = true
			return nil
		},
	}

	if err := sp.prepareScaleUpMounts(cluster); err != nil {
		t.Fatalf("prepareScaleUpMounts failed: %v", err)
	}
	if sp.needMirrorRegistry {
		t.Fatalf("expected needMirrorRegistry=false for homogeneous amd64 scale-up")
	}
	if err := sp.MirrorRegistry(cluster); err != nil {
		t.Fatalf("MirrorRegistry failed: %v", err)
	}
	if mirrorCalled {
		t.Fatalf("MirrorRegistry should not be invoked during homogeneous single-arch scale-up")
	}
}

func TestScaleProcessorArm64ClusterScaleUpAmd64ProbesMaster0(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	k8sAMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:aaaa0000amd64"
	k8sARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:bbbb0000arm64"

	cases := []struct {
		name   string
		mounts []v2.MountImage
	}{
		{
			name: "legacy_empty_arch",
			mounts: []v2.MountImage{
				{
					Name:       "existing-arm64-ctr",
					Type:       v2.RootfsImage,
					ImageName:  k8sImg,
					Arch:       "",
					MountPoint: "/mnt/arm64",
					Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
				},
			},
		},
		{
			name:   "missing_status_mounts",
			mounts: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := &multiArchMockBuildah{
				digestByImgArch: map[string]string{
					k8sImg + "|amd64": k8sAMD,
					k8sImg + "|arm64": k8sARM,
				},
			}
			cluster := &v2.Cluster{
				Spec: v2.ClusterSpec{
					Image: v2.ImageList{k8sImg},
					Hosts: []v2.Host{
						{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
						{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
					},
				},
				Status: v2.ClusterStatus{
					Mounts: tc.mounts,
				},
			}

			var probedHosts []string
			sp := &ScaleProcessor{
				maintenanceContext: context.Background(),
				Buildah:            mock,
				NodesToJoin:        []string{"10.0.0.2:22"},
				IsScaleUp:          true,
				detectHostsArchFn: func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
					probedHosts = append([]string(nil), hosts...)
					m := make(map[string]string, len(hosts))
					for _, h := range hosts {
						if h == "10.0.0.1:22" {
							m[h] = "arm64"
						} else {
							m[h] = "amd64"
						}
					}
					return m, []string{"amd64", "arm64"}, nil
				},
			}

			if err := sp.prepareScaleUpMounts(cluster); err != nil {
				t.Fatalf("prepareScaleUpMounts failed: %v", err)
			}

			probedMaster0 := false
			for _, h := range probedHosts {
				if h == "10.0.0.1:22" {
					probedMaster0 = true
					break
				}
			}
			if !probedMaster0 {
				t.Fatalf("expected master0 (10.0.0.1:22) to be probed, probedHosts=%v", probedHosts)
			}
			if !sp.needMirrorRegistry {
				t.Fatalf("expected needMirrorRegistry=true when scaling arm64 cluster with amd64 node")
			}
			if len(cluster.Status.Mounts) != 2 {
				t.Fatalf("expected 2 rootfs mounts (arm64 + amd64), got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
			}
			if cluster.GetRootfsImageByArch("arm64") == nil || cluster.GetRootfsImageByArch("amd64") == nil {
				t.Fatalf("expected both arm64 and amd64 rootfs mounts present, got %+v", cluster.Status.Mounts)
			}
		})
	}
}

type stubClusterFile struct {
	clusterfile.Interface
	cluster *v2.Cluster
}

func (s *stubClusterFile) GetCluster() *v2.Cluster {
	return s.cluster
}

func (s *stubClusterFile) GetRuntimeConfig() pkgRuntime.Config {
	return k8stypes.NewKubeadmConfig()
}

func TestInstallProcessorMixedArchGuard(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	newMixedCluster := func() *v2.Cluster {
		c := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8sImg},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:       "rootfs-amd64",
						Type:       v2.RootfsImage,
						ImageName:  k8sImg,
						Arch:       "amd64",
						MountPoint: "/mnt/amd64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
					},
					{
						Name:       "rootfs-arm64",
						Type:       v2.RootfsImage,
						ImageName:  k8sImg,
						Arch:       "arm64",
						MountPoint: "/mnt/arm64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
					},
				},
			},
		}
		c.Name = "mixed-install-test"
		return c
	}

	t.Run("allow_app_image_and_preserve_dual_arch_rootfs", func(t *testing.T) {
		cluster := newMixedCluster()
		mock := &multiArchMockBuildah{}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{"example.com/calico:v3.29.0"},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("expected AppImage install on mixed-arch cluster to succeed, got: %v", err)
		}
		if len(ip.NewMounts) != 1 || ip.NewMounts[0].Type != v2.AppImage {
			t.Fatalf("expected 1 AppImage in NewMounts, got %+v", ip.NewMounts)
		}
		if cluster.GetRootfsImageByArch("amd64") == nil || cluster.GetRootfsImageByArch("arm64") == nil {
			t.Fatalf("expected both amd64 and arm64 rootfs mounts preserved, got %+v", cluster.Status.Mounts)
		}
		if len(cluster.Status.Mounts) != 3 {
			t.Fatalf("expected 3 mounts (2 rootfs + 1 app), got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
		}
	})

	for _, tc := range []struct {
		name string
		img  string
	}{
		{name: "reject_rootfs_image", img: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.9"},
		{name: "reject_patch_image", img: "example.com/patch:v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newMixedCluster()
			mock := &multiArchMockBuildah{}
			ip := &InstallProcessor{
				maintenanceContext: context.Background(),
				ClusterFile:        &stubClusterFile{cluster: cluster},
				Buildah:            mock,
				NewImages:          []string{tc.img},
			}
			err := ip.PreProcess(cluster)
			if err == nil {
				t.Fatalf("expected error installing %s on mixed-arch cluster, got nil", tc.img)
			}
			for _, want := range []string{"mixed-architecture", "AppImage", "not supported"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q missing expected substring %q", err.Error(), want)
				}
			}
			if len(mock.createdRefs) != 0 {
				t.Fatalf("expected no containers created when rejected, createdRefs=%v", mock.createdRefs)
			}
			if len(cluster.Status.Mounts) != 2 {
				t.Fatalf("expected original 2 rootfs mounts untouched, got %+v", cluster.Status.Mounts)
			}
		})
	}
}
