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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/labring/sealos/pkg/buildah"
	"github.com/labring/sealos/pkg/clusterfile"
	"github.com/labring/sealos/pkg/constants"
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
	digestByImgArch          map[string]string // "<imgName>|<arch>" -> "<repo>@sha256:..."
	resolveErr               map[string]error
	pullErrByRef             map[string]error
	createErrByRef           map[string]error
	inspectOutByRef          map[string]*buildah.InspectOutput
	inspectErrByRef          map[string]error
	requirePullBeforeInspect map[string]bool
	pulledSet                map[string]bool
	pulledRefs               []string
	pulledArchs              []string
	createdRefs              []string
	createdArchs             []string
	createdNames             []string
	deletedNames             []string
	deleteErr                error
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
	if m.requirePullBeforeInspect[name] && !m.pulledSet[name] {
		return nil, fmt.Errorf("image %q not present in local storage", name)
	}
	if err := m.inspectErrByRef[name]; err != nil {
		return nil, err
	}
	if out, ok := m.inspectOutByRef[name]; ok {
		return out, nil
	}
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
	if strings.Contains(name, "calico") || strings.Contains(name, "openebs") || strings.Contains(name, "helm") || strings.Contains(name, "single-app") {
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
	for _, ref := range imageNames {
		if err := m.pullErrByRef[ref]; err != nil {
			return err
		}
	}
	if m.pulledSet == nil {
		m.pulledSet = make(map[string]bool)
	}
	for _, ref := range imageNames {
		m.pulledSet[ref] = true
	}
	m.pulledRefs = append(m.pulledRefs, imageNames...)
	m.pulledArchs = append(m.pulledArchs, extractArchFromOpts(opts))
	return nil
}

func (m *multiArchMockBuildah) Create(name, image string, opts ...buildah.FlagSetter) (containerbuildah.BuilderInfo, error) {
	if err := m.createErrByRef[image]; err != nil {
		return containerbuildah.BuilderInfo{}, err
	}
	arch := extractArchFromOpts(opts)
	m.createdRefs = append(m.createdRefs, image)
	m.createdArchs = append(m.createdArchs, arch)
	m.createdNames = append(m.createdNames, name)
	mp := "/mnt/" + name
	if arch != "" {
		mp = "/mnt/" + arch + "/" + name
	}
	return containerbuildah.BuilderInfo{
		Container:  name,
		MountPoint: mp,
	}, nil
}

func (m *multiArchMockBuildah) Delete(name string) error {
	m.deletedNames = append(m.deletedNames, name)
	if m.deleteErr != nil {
		return m.deleteErr
	}
	return nil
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

func (s *stubClusterFile) Process() error {
	return nil
}

func (s *stubClusterFile) GetCluster() *v2.Cluster {
	return s.cluster
}

func (s *stubClusterFile) GetConfigs() []v2.Config {
	return nil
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

	t.Run("reject_patch_image", func(t *testing.T) {
		cluster := newMixedCluster()
		mock := &multiArchMockBuildah{}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{"example.com/patch:v2"},
		}
		err := ip.PreProcess(cluster)
		if err == nil {
			t.Fatalf("expected error installing PatchImage on mixed-arch cluster, got nil")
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

func makeRootfsInspectOutput(version, arch string, extraEnv ...string) *buildah.InspectOutput {
	env := append([]string{
		"ARCH_MARKER=" + arch,
		v2.ImageKubeVersionEnvSysKey + "=" + version,
		v2.ImageCRIEndpointSysKey + "=/run/sealos-containerd/containerd.sock",
		v2.ImageCRIConfigSysKey + "=/etc/sealos-containerd/config.toml",
		v2.ImageCRIBinDirSysKey + "=/opt/sealos-cri/bin",
		"criData=/var/lib/sealos-containerd",
		"registryPort=5000",
	}, extraEnv...)
	return &buildah.InspectOutput{
		OCIv1: &ociv1.Image{
			Platform: ociv1.Platform{OS: "linux", Architecture: arch},
			Config: ociv1.ImageConfig{
				Labels: map[string]string{
					v2.ImageTypeKeys[0]:    string(v2.RootfsImage),
					v2.ImageVersionKeys[0]: v2.ImageVersionList[0],
					v2.ImageKubeVersionKey: version,
				},
				Env: env,
			},
		},
	}
}

func TestInstallProcessorMixedArchRootfsUpgrade(t *testing.T) {
	k8s134 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13"
	k8s135 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	k8s136 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	k8s135AMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000amd64"
	k8s135ARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000arm64"

	newMixedCluster := func(kubeVer, imgName string) *v2.Cluster {
		c := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{imgName},
				Env:   []string{"SPEC_ONLY=from-spec", "OVERRIDE_KEY=from-spec"},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:       "old-rootfs-amd64",
						Type:       v2.RootfsImage,
						ImageName:  imgName,
						Arch:       "amd64",
						MountPoint: "/mnt/old-amd64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: kubeVer},
						Env: map[string]string{
							v2.ImageKubeVersionEnvSysKey: kubeVer,
							v2.ImageCRIEndpointSysKey:     "/run/sealos-containerd/containerd.sock",
							v2.ImageCRIConfigSysKey:       "/etc/sealos-containerd/config.toml",
							v2.ImageCRIBinDirSysKey:       "/opt/sealos-cri/bin",
							"criData":                     "/data/custom-containerd",
							"registryPort":                "5050",
						},
					},
					{
						Name:       "old-rootfs-arm64",
						Type:       v2.RootfsImage,
						ImageName:  imgName,
						Arch:       "arm64",
						MountPoint: "/mnt/old-arm64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: kubeVer},
						Env: map[string]string{
							v2.ImageKubeVersionEnvSysKey: kubeVer,
							v2.ImageCRIEndpointSysKey:     "/run/sealos-containerd/containerd.sock",
							v2.ImageCRIConfigSysKey:       "/etc/sealos-containerd/config.toml",
							v2.ImageCRIBinDirSysKey:       "/opt/sealos-cri/bin",
							"criData":                     "/data/custom-containerd",
							"registryPort":                "5050",
						},
					},
				},
			},
		}
		c.Name = "mixed-upgrade-test"
		return c
	}

	t.Run("full_pipeline_v134_to_v135", func(t *testing.T) {
		cluster := newMixedCluster("v1.34.13", k8s134)
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135ARM: makeRootfsInspectOutput("v1.35.12", "arm64"),
			},
		}

		var probedHosts []string
		var mirrored []v2.MountImage
		var mergeUsed bool
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			ExtraEnvs:          map[string]string{"OVERRIDE_KEY": "from-cli", "EXTRA_ONLY": "from-cli"},
			detectHostsArchFn: func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
				probedHosts = append([]string(nil), hosts...)
				return map[string]string{
					"10.0.0.1:22": "amd64",
					"10.0.0.2:22": "arm64",
				}, []string{"amd64", "arm64"}, nil
			},
			mirrorRegistryFn: func(_ *v2.Cluster, mounts []v2.MountImage, useMerge bool) error {
				mirrored = append(mirrored, mounts...)
				mergeUsed = useMerge
				return nil
			},
		}

		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		if len(probedHosts) != 2 {
			t.Fatalf("expected all master+node hosts probed for mixed-arch RootfsImage upgrade, got %v", probedHosts)
		}
		if ip.hostArchs["10.0.0.1:22"] != "amd64" || ip.hostArchs["10.0.0.2:22"] != "arm64" {
			t.Fatalf("expected ip.hostArchs populated, got %+v", ip.hostArchs)
		}
		if !reflect.DeepEqual(mock.pulledRefs, []string{k8s135AMD, k8s135ARM}) {
			t.Fatalf("pulledRefs = %v, want [%s %s]", mock.pulledRefs, k8s135AMD, k8s135ARM)
		}
		if len(ip.NewMounts) != 2 || ip.NewMounts[0].Arch != "amd64" || ip.NewMounts[1].Arch != "arm64" {
			t.Fatalf("expected 2 arch mounts in NewMounts, got %+v", ip.NewMounts)
		}
		for _, m := range ip.NewMounts {
			if m.Env[v2.ImageCRIEndpointSysKey] != "/run/sealos-containerd/containerd.sock" {
				t.Fatalf("lost SEALOS_SYS_CRI_ENDPOINT on %s mount: %+v", m.Arch, m.Env)
			}
			if m.Env["criData"] != "/data/custom-containerd" || m.Env["registryPort"] != "5050" {
				t.Fatalf("lost custom existing rootfs env on %s mount: %+v", m.Arch, m.Env)
			}
			if m.Env[v2.ImageKubeVersionEnvSysKey] != "v1.35.12" {
				t.Fatalf("expected updated SEALOS_SYS_KUBE_VERSION=v1.35.12 on %s mount, got %q", m.Arch, m.Env[v2.ImageKubeVersionEnvSysKey])
			}
			if m.Env["SPEC_ONLY"] != "from-spec" || m.Env["OVERRIDE_KEY"] != "from-cli" || m.Env["EXTRA_ONLY"] != "from-cli" {
				t.Fatalf("unexpected env precedence on %s mount: %+v", m.Arch, m.Env)
			}
		}

		if err := ip.MirrorRegistry(cluster); err != nil {
			t.Fatalf("MirrorRegistry failed: %v", err)
		}
		if !mergeUsed {
			t.Fatalf("expected MirrorRegistryWithMerge enabled for mixed-arch RootfsImage upgrade")
		}
		if len(mirrored) != 2 {
			t.Fatalf("expected both arch mounts passed to MirrorRegistry, got %d", len(mirrored))
		}

		rtStub := &stubUpgradeRuntime{}
		ip.Runtime = rtStub
		if err := ip.UpgradeIfNeed(cluster); err != nil {
			t.Fatalf("UpgradeIfNeed failed: %v", err)
		}
		if !reflect.DeepEqual(rtStub.upgradeCalls, []string{"v1.35.12"}) {
			t.Fatalf("expected Runtime.Upgrade called exactly once with v1.35.12, got %v", rtStub.upgradeCalls)
		}
		if len(cluster.Status.Mounts) != 2 {
			t.Fatalf("expected 2 replaced rootfs mounts after upgrade, got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
		}
		if cluster.GetRootfsImageByArch("amd64").ImageName != k8s135 || cluster.GetRootfsImageByArch("arm64").ImageName != k8s135 {
			t.Fatalf("expected both arch mounts upgraded to %s, got %+v", k8s135, cluster.Status.Mounts)
		}
		if !reflect.DeepEqual([]string(cluster.Spec.Image), []string{k8s135}) {
			t.Fatalf("expected Spec.Image replaced with [%s], got %v", k8s135, cluster.Spec.Image)
		}
		if !reflect.DeepEqual(mock.deletedNames, []string{"old-rootfs-amd64", "old-rootfs-arm64"}) {
			t.Fatalf("expected both old rootfs containers deleted, got %v", mock.deletedNames)
		}
	})

	t.Run("missing_arm64_fails_closed_and_rolls_back_amd64", func(t *testing.T) {
		cluster := newMixedCluster("v1.34.13", k8s134)
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD, // arm64 intentionally missing
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}

		err := ip.PreProcess(cluster)
		if err == nil || !strings.Contains(err.Error(), "arm64") {
			t.Fatalf("expected fail-closed arm64 resolution error, got %v", err)
		}
		if len(mock.createdNames) != 1 || !reflect.DeepEqual(mock.deletedNames, mock.createdNames) {
			t.Fatalf("expected created amd64 container rolled back: created=%v deleted=%v", mock.createdNames, mock.deletedNames)
		}
		if len(cluster.Status.Mounts) != 2 || cluster.Status.Mounts[0].ImageName != k8s134 || cluster.Status.Mounts[1].ImageName != k8s134 {
			t.Fatalf("cluster.Status.Mounts must remain untouched on rollback: %+v", cluster.Status.Mounts)
		}
		if !reflect.DeepEqual([]string(cluster.Spec.Image), []string{k8s134}) {
			t.Fatalf("cluster.Spec.Image must remain untouched on rollback: %v", cluster.Spec.Image)
		}
	})

	for _, tc := range []struct {
		name      string
		currVer   string
		currImg   string
		targetVer string
		targetImg string
		wantErr   string
	}{
		{
			name:      "reject_minor_skip_134_to_136",
			currVer:   "v1.34.13",
			currImg:   k8s134,
			targetVer: "v1.36.8",
			targetImg: k8s136,
			wantErr:   "more than one minor",
		},
		{
			name:      "reject_downgrade_135_to_134",
			currVer:   "v1.35.12",
			currImg:   k8s135,
			targetVer: "v1.34.13",
			targetImg: k8s134,
			wantErr:   "older version",
		},
		{
			name:      "reject_major_jump_136_to_200",
			currVer:   "v1.36.8",
			currImg:   k8s136,
			targetVer: "v2.0.0",
			targetImg: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v2.0.0",
			wantErr:   "major versions",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newMixedCluster(tc.currVer, tc.currImg)
			mock := &multiArchMockBuildah{
				inspectOutByRef: map[string]*buildah.InspectOutput{
					tc.targetImg: makeRootfsInspectOutput(tc.targetVer, "amd64"),
				},
			}
			ip := &InstallProcessor{
				maintenanceContext: context.Background(),
				ClusterFile:        &stubClusterFile{cluster: cluster},
				Buildah:            mock,
				NewImages:          []string{tc.targetImg},
			}
			err := ip.PreProcess(cluster)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
			if len(mock.pulledRefs) != 0 || len(mock.createdRefs) != 0 {
				t.Fatalf("must fail before pull/create: pulled=%v created=%v", mock.pulledRefs, mock.createdRefs)
			}
			if len(cluster.Status.Mounts) != 2 {
				t.Fatalf("cluster.Status.Mounts must remain untouched: %+v", cluster.Status.Mounts)
			}
		})
	}

	t.Run("same_version_replay_is_allowed", func(t *testing.T) {
		k8s134Rebuild := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13-r2"
		k8s134AMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13420000amd64"
		k8s134ARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13420000arm64"
		cluster := newMixedCluster("v1.34.13", k8s134)
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s134Rebuild + "|amd64": k8s134AMD,
				k8s134Rebuild + "|arm64": k8s134ARM,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s134Rebuild: makeRootfsInspectOutput("v1.34.13", "amd64"),
				k8s134AMD:     makeRootfsInspectOutput("v1.34.13", "amd64"),
				k8s134ARM:     makeRootfsInspectOutput("v1.34.13", "arm64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s134Rebuild},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("expected same-version replay to be allowed, got %v", err)
		}
		if len(ip.NewMounts) != 2 {
			t.Fatalf("expected 2 mounts for same-version replay, got %+v", ip.NewMounts)
		}
	})

	t.Run("host_arch_detection_failure_fails_closed", func(t *testing.T) {
		cluster := newMixedCluster("v1.34.13", k8s134)
		mock := &multiArchMockBuildah{
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135: makeRootfsInspectOutput("v1.35.12", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return nil, nil, errors.New("ssh unreachable on 10.0.0.2:22")
			},
		}
		err := ip.PreProcess(cluster)
		if err == nil || !strings.Contains(err.Error(), "ssh unreachable") {
			t.Fatalf("expected fail-closed host arch detection error, got %v", err)
		}
		if len(mock.pulledRefs) != 0 || len(mock.createdRefs) != 0 {
			t.Fatalf("must not pull or create containers when host arch detection fails")
		}
	})

	t.Run("delete_old_container_failure_is_best_effort", func(t *testing.T) {
		cluster := newMixedCluster("v1.34.13", k8s134)
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135ARM: makeRootfsInspectOutput("v1.35.12", "arm64"),
			},
			deleteErr: errors.New("container busy"),
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		ip.Runtime = &stubUpgradeRuntime{}
		if err := ip.UpgradeIfNeed(cluster); err != nil {
			t.Fatalf("UpgradeIfNeed must succeed even when old container delete fails, got %v", err)
		}
		if len(mock.deletedNames) != 2 {
			t.Fatalf("expected delete attempted for both old containers, got %v", mock.deletedNames)
		}
		if cluster.GetRootfsImageByArch("amd64").ImageName != k8s135 || cluster.GetRootfsImageByArch("arm64").ImageName != k8s135 {
			t.Fatalf("expected mounts still replaced with %s", k8s135)
		}
	})
}

func TestMountClusterImagesMultiArchAppImagesAndSingleArchFallback(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	calicoImg := "example.com/calico:v3.27.4"
	openebsImg := "example.com/openebs:v4.0"

	k8sAMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:aaaa0000amd64"
	k8sARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:bbbb0000arm64"
	calicoAMD := "example.com/calico@sha256:11110000amd64"
	calicoARM := "example.com/calico@sha256:22220000arm64"
	openebsAMD := "example.com/openebs@sha256:33330000amd64"

	mock := &multiArchMockBuildah{
		digestByImgArch: map[string]string{
			k8sImg + "|amd64":     k8sAMD,
			k8sImg + "|arm64":     k8sARM,
			calicoImg + "|amd64":  calicoAMD,
			calicoImg + "|arm64":  calicoARM,
			openebsImg + "|amd64": openebsAMD, // single-arch app: arm64 missing
		},
	}

	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Image: v2.ImageList{k8sImg, calicoImg, openebsImg},
		},
	}

	if err := MountClusterImages(mock, cluster, false, "amd64", "arm64"); err != nil {
		t.Fatalf("MountClusterImages failed: %v", err)
	}

	// Expected mounts: k8s(amd64), k8s(arm64), calico(amd64), calico(arm64), openebs(amd64).
	if len(cluster.Status.Mounts) != 5 {
		t.Fatalf("expected 5 mounts, got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
	}
	calicoMounts := findMountsByImageName(cluster.Status.Mounts, calicoImg)
	if len(calicoMounts) != 2 {
		t.Fatalf("expected 2 calico arch mounts, got %+v", calicoMounts)
	}
	if calicoMounts[0].Arch != "amd64" || calicoMounts[1].Arch != "arm64" {
		t.Fatalf("expected calico amd64 + arm64 mounts, got %+v", calicoMounts)
	}
	if calicoMounts[0].Name == calicoMounts[1].Name {
		t.Fatalf("multi-arch calico mounts must have distinct container names")
	}

	openebsMounts := findMountsByImageName(cluster.Status.Mounts, openebsImg)
	if len(openebsMounts) != 1 || openebsMounts[0].Arch != "amd64" {
		t.Fatalf("expected single-arch openebs to degrade gracefully with 1 amd64 mount, got %+v", openebsMounts)
	}

	// Re-running MountClusterImages reuses container names per (ImageName, Arch).
	prevAMDName := calicoMounts[0].Name
	prevARMName := calicoMounts[1].Name
	if err := MountClusterImages(mock, cluster, false, "amd64", "arm64"); err != nil {
		t.Fatalf("second MountClusterImages failed: %v", err)
	}
	calicoMountsAfter := findMountsByImageName(cluster.Status.Mounts, calicoImg)
	if len(calicoMountsAfter) != 2 || calicoMountsAfter[0].Name != prevAMDName || calicoMountsAfter[1].Name != prevARMName {
		t.Fatalf("expected container names reused per (ImageName, Arch), before=(%s,%s) after=%+v", prevAMDName, prevARMName, calicoMountsAfter)
	}
}

type stubUpgradeRuntime struct {
	pkgRuntime.Interface
	upgradeCalls []string
}

func (s *stubUpgradeRuntime) Upgrade(version string) error {
	s.upgradeCalls = append(s.upgradeCalls, version)
	return nil
}

type recordingGuest struct {
	applyCalls int
	lastMounts []v2.MountImage
}

func (r *recordingGuest) Apply(_ *v2.Cluster, mounts []v2.MountImage, _ []string) error {
	r.applyCalls++
	r.lastMounts = append([]v2.MountImage(nil), mounts...)
	return nil
}

func (r *recordingGuest) Delete(_ *v2.Cluster) error {
	return nil
}

func TestInstallProcessorMultiArchAppImageAndOverride(t *testing.T) {
	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	calicoImg := "example.com/calico:v3.27.4"
	calicoAMD := "example.com/calico@sha256:11110000amd64"
	calicoARM := "example.com/calico@sha256:22220000arm64"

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
		c.Name = "mixed-app-install"
		return c
	}

	t.Run("fresh_multi_arch_app_install_and_merge_mirror", func(t *testing.T) {
		cluster := newMixedCluster()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
		}
		var mirrored []v2.MountImage
		var mergeUsed bool
		guestStub := &recordingGuest{}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			Guest:              guestStub,
			NewImages:          []string{calicoImg},
			ExtraEnvs:          map[string]string{"CALICO_MTU": "1440"},
			mirrorRegistryFn: func(_ *v2.Cluster, mounts []v2.MountImage, useMerge bool) error {
				mirrored = append(mirrored, mounts...)
				mergeUsed = useMerge
				return nil
			},
		}

		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		if len(ip.NewMounts) != 2 {
			t.Fatalf("expected 2 arch mounts in NewMounts, got %d: %+v", len(ip.NewMounts), ip.NewMounts)
		}
		if ip.NewMounts[0].Arch != "amd64" || ip.NewMounts[1].Arch != "arm64" {
			t.Fatalf("unexpected NewMounts archs: %+v", ip.NewMounts)
		}
		if ip.NewMounts[0].Env["CALICO_MTU"] != "1440" || ip.NewMounts[1].Env["CALICO_MTU"] != "1440" {
			t.Fatalf("expected ExtraEnvs merged into both arch mounts: %+v", ip.NewMounts)
		}
		if len(cluster.Status.Mounts) != 4 {
			t.Fatalf("expected 4 total mounts (2 rootfs + 2 calico), got %d", len(cluster.Status.Mounts))
		}

		if err := ip.MirrorRegistry(cluster); err != nil {
			t.Fatalf("MirrorRegistry failed: %v", err)
		}
		if !mergeUsed {
			t.Fatalf("expected InstallProcessor.MirrorRegistry to enable merge on mixed-arch cluster")
		}
		if len(mirrored) != 2 {
			t.Fatalf("expected both calico arch mounts sent to MirrorRegistry, got %d", len(mirrored))
		}

		rtStub := &stubUpgradeRuntime{}
		ip.Runtime = rtStub
		if err := ip.UpgradeIfNeed(cluster); err != nil {
			t.Fatalf("UpgradeIfNeed failed: %v", err)
		}
		if len(rtStub.upgradeCalls) != 0 {
			t.Fatalf("UpgradeIfNeed should not invoke Upgrade for AppImage, got %v", rtStub.upgradeCalls)
		}

		if err := ip.RunGuest(cluster); err != nil {
			t.Fatalf("RunGuest failed: %v", err)
		}
		if guestStub.applyCalls != 1 {
			t.Fatalf("expected RunGuest to call Guest.Apply once, got %d", guestStub.applyCalls)
		}
	})

	t.Run("override_multi_arch_app_cleans_all_old_arch_containers", func(t *testing.T) {
		prevOverride := ForceOverride
		ForceOverride = true
		defer func() { ForceOverride = prevOverride }()

		cluster := newMixedCluster()
		cluster.Spec.Image = append(cluster.Spec.Image, calicoImg)
		cluster.Status.Mounts = append(cluster.Status.Mounts,
			v2.MountImage{Name: "old-calico-amd64", Type: v2.AppImage, ImageName: calicoImg, Arch: "amd64", MountPoint: "/mnt/old-amd"},
			v2.MountImage{Name: "old-calico-arm64", Type: v2.AppImage, ImageName: calicoImg, Arch: "arm64", MountPoint: "/mnt/old-arm"},
		)

		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{calicoImg},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("override PreProcess failed: %v", err)
		}
		if len(mock.deletedNames) != 2 || mock.deletedNames[0] != "old-calico-amd64" || mock.deletedNames[1] != "old-calico-arm64" {
			t.Fatalf("expected both old arch containers deleted, got %v", mock.deletedNames)
		}
		calicoMounts := findMountsByImageName(cluster.Status.Mounts, calicoImg)
		if len(calicoMounts) != 2 {
			t.Fatalf("expected 2 fresh calico mounts after override, got %+v", calicoMounts)
		}
		if calicoMounts[0].Name == "old-calico-amd64" || calicoMounts[1].Name == "old-calico-arm64" {
			t.Fatalf("stale container names remained after override: %+v", calicoMounts)
		}
	})

	t.Run("legacy_empty_arch_cluster_probes_hosts_for_multi_arch_app", func(t *testing.T) {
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
						Name:       "rootfs-legacy",
						Type:       v2.RootfsImage,
						ImageName:  k8sImg,
						Arch:       "",
						MountPoint: "/mnt/legacy",
						Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
					},
				},
			},
		}
		cluster.Name = "legacy-probe-install"
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
		}
		var mergeUsed bool
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{calicoImg},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
			mirrorRegistryFn: func(_ *v2.Cluster, _ []v2.MountImage, useMerge bool) error {
				mergeUsed = useMerge
				return nil
			},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		if len(ip.NewMounts) != 2 {
			t.Fatalf("expected 2 arch mounts via probed cluster archs, got %+v", ip.NewMounts)
		}
		if err := ip.MirrorRegistry(cluster); err != nil {
			t.Fatalf("MirrorRegistry failed: %v", err)
		}
		if !mergeUsed {
			t.Fatalf("expected merge enabled when probed cluster has multiple archs")
		}
	})

	t.Run("skip_installed_app_when_force_override_is_false", func(t *testing.T) {
		prevOverride := ForceOverride
		ForceOverride = false
		defer func() { ForceOverride = prevOverride }()

		cluster := newMixedCluster()
		cluster.Spec.Image = append(cluster.Spec.Image, calicoImg)
		cluster.Status.Mounts = append(cluster.Status.Mounts,
			v2.MountImage{Name: "old-calico-amd64", Type: v2.AppImage, ImageName: calicoImg, Arch: "amd64", MountPoint: "/mnt/old-amd"},
			v2.MountImage{Name: "old-calico-arm64", Type: v2.AppImage, ImageName: calicoImg, Arch: "arm64", MountPoint: "/mnt/old-arm"},
		)

		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{calicoImg},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		if len(ip.NewMounts) != 0 {
			t.Fatalf("expected 0 NewMounts when ForceOverride=false and app already installed, got %+v", ip.NewMounts)
		}
		if len(mock.deletedNames) != 0 || len(mock.pulledRefs) != 0 || len(mock.createdRefs) != 0 {
			t.Fatalf("expected no delete/pull/create calls when skipped, deleted=%v pulled=%v created=%v", mock.deletedNames, mock.pulledRefs, mock.createdRefs)
		}
		calicoMounts := findMountsByImageName(cluster.Status.Mounts, calicoImg)
		if len(calicoMounts) != 2 || calicoMounts[0].Name != "old-calico-amd64" || calicoMounts[1].Name != "old-calico-arm64" {
			t.Fatalf("existing calico mounts should remain untouched: %+v", calicoMounts)
		}
	})

	t.Run("single_arch_app_and_default_manifest_fallback_on_mixed_cluster", func(t *testing.T) {
		singleImg := "example.com/single-app:v1"
		singleAMD := "example.com/single-app@sha256:55550000amd64"
		defaultOnlyImg := "example.com/helm:v3"

		cluster := newMixedCluster()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				singleImg + "|amd64": singleAMD, // arm64 intentionally missing
				// defaultOnlyImg has neither amd64 nor arm64 in resolver -> falls back to default manifest
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{singleImg, defaultOnlyImg},
		}
		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed for single-arch/default fallback apps: %v", err)
		}
		if len(ip.NewMounts) != 2 {
			t.Fatalf("expected 2 NewMounts (1 single-arch amd64 + 1 default fallback), got %d: %+v", len(ip.NewMounts), ip.NewMounts)
		}
		singleMounts := findMountsByImageName(cluster.Status.Mounts, singleImg)
		if len(singleMounts) != 1 || singleMounts[0].Arch != "amd64" {
			t.Fatalf("expected single-arch app degraded to 1 amd64 mount, got %+v", singleMounts)
		}
		defaultMounts := findMountsByImageName(cluster.Status.Mounts, defaultOnlyImg)
		if len(defaultMounts) != 1 || defaultMounts[0].Arch != "" {
			t.Fatalf("expected unmatched app to fall back to default manifest mount with empty arch, got %+v", defaultMounts)
		}
	})
}

func TestMountAppImageForArchsPartialFailureRollback(t *testing.T) {
	calicoImg := "example.com/calico:v3.27.4"
	calicoAMD := "example.com/calico@sha256:11110000amd64"
	calicoARM := "example.com/calico@sha256:22220000arm64"

	newClusterWithRootfs := func() *v2.Cluster {
		return &v2.Cluster{
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{Name: "rootfs-amd64", Type: v2.RootfsImage, ImageName: "example.com/k8s:v1.36.8", Arch: "amd64"},
					{Name: "rootfs-arm64", Type: v2.RootfsImage, ImageName: "example.com/k8s:v1.36.8", Arch: "arm64"},
				},
			},
		}
	}

	t.Run("second_arch_pull_failure_rolls_back_first_arch_container", func(t *testing.T) {
		cluster := newClusterWithRootfs()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
			pullErrByRef: map[string]error{
				calicoARM: errors.New("arm64 registry timeout"),
			},
		}

		_, err := mountAppImageForArchs(mock, cluster, calicoImg, []string{"amd64", "arm64"}, false, nil)
		if err == nil || !strings.Contains(err.Error(), "arm64 registry timeout") {
			t.Fatalf("expected arm64 pull failure, got %v", err)
		}
		if len(findMountsByImageName(cluster.Status.Mounts, calicoImg)) != 0 {
			t.Fatalf("cluster.Status.Mounts must not contain partial app mount after rollback: %+v", cluster.Status.Mounts)
		}
		if len(mock.createdNames) != 1 {
			t.Fatalf("expected 1 container created before failure, got %v", mock.createdNames)
		}
		if !reflect.DeepEqual(mock.deletedNames, mock.createdNames) {
			t.Fatalf("expected rollback to delete created container %v, deleted=%v", mock.createdNames, mock.deletedNames)
		}
	})

	t.Run("second_arch_create_failure_rolls_back_first_arch_container", func(t *testing.T) {
		cluster := newClusterWithRootfs()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
			createErrByRef: map[string]error{
				calicoARM: errors.New("overlayfs mount failed"),
			},
		}

		_, err := mountAppImageForArchs(mock, cluster, calicoImg, []string{"amd64", "arm64"}, false, nil)
		if err == nil || !strings.Contains(err.Error(), "overlayfs mount failed") {
			t.Fatalf("expected arm64 create failure, got %v", err)
		}
		if len(findMountsByImageName(cluster.Status.Mounts, calicoImg)) != 0 {
			t.Fatalf("cluster.Status.Mounts must not contain partial app mount after rollback: %+v", cluster.Status.Mounts)
		}
		if len(mock.createdNames) != 1 || !reflect.DeepEqual(mock.deletedNames, mock.createdNames) {
			t.Fatalf("expected rollback to delete %v, got deleted=%v", mock.createdNames, mock.deletedNames)
		}
	})

	t.Run("reuse_existing_preserves_preexisting_container_on_second_arch_failure", func(t *testing.T) {
		cluster := newClusterWithRootfs()
		cluster.Status.Mounts = append(cluster.Status.Mounts, v2.MountImage{
			Name:       "preexisting-calico-amd64",
			Type:       v2.AppImage,
			ImageName:  calicoImg,
			Arch:       "amd64",
			MountPoint: "/mnt/preexisting-amd64",
		})
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				calicoImg + "|amd64": calicoAMD,
				calicoImg + "|arm64": calicoARM,
			},
			pullErrByRef: map[string]error{
				calicoARM: errors.New("arm64 pull failed"),
			},
		}

		_, err := mountAppImageForArchs(mock, cluster, calicoImg, []string{"amd64", "arm64"}, true, nil)
		if err == nil {
			t.Fatalf("expected error on second arch pull failure")
		}
		if len(mock.deletedNames) != 0 {
			t.Fatalf("must not delete pre-existing reused container, deleted=%v", mock.deletedNames)
		}
		mounts := findMountsByImageName(cluster.Status.Mounts, calicoImg)
		if len(mounts) != 1 || mounts[0].Name != "preexisting-calico-amd64" || mounts[0].MountPoint != "/mnt/preexisting-amd64" {
			t.Fatalf("pre-existing mount should remain unmodified on rollback: %+v", mounts)
		}
	})

	t.Run("nil_oci_metadata_returns_error_and_cleans_up_container", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			out  *buildah.InspectOutput
		}{
			{name: "nil_inspect_output", out: nil},
			{name: "nil_ociv1_field", out: &buildah.InspectOutput{OCIv1: nil}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cluster := newClusterWithRootfs()
				mock := &multiArchMockBuildah{
					digestByImgArch: map[string]string{
						calicoImg + "|amd64": calicoAMD,
						calicoImg + "|arm64": calicoARM,
					},
					inspectOutByRef: map[string]*buildah.InspectOutput{
						calicoARM: tc.out,
					},
				}

				_, err := mountAppImageForArchs(mock, cluster, calicoImg, []string{"amd64", "arm64"}, false, nil)
				if err == nil || !strings.Contains(err.Error(), "empty OCI metadata") {
					t.Fatalf("expected empty OCI metadata error, got %v", err)
				}
				if len(findMountsByImageName(cluster.Status.Mounts, calicoImg)) != 0 {
					t.Fatalf("cluster.Status.Mounts must remain clean: %+v", cluster.Status.Mounts)
				}
				if len(mock.createdNames) != 2 || !reflect.DeepEqual(mock.deletedNames, mock.createdNames) {
					t.Fatalf("expected both created containers cleaned up: created=%v deleted=%v", mock.createdNames, mock.deletedNames)
				}
			})
		}
	})
}

func TestScaleProcessorHeterogeneousScaleUpBackfillsAppImages(t *testing.T) {
	origRuntimeRoot := constants.DefaultRuntimeRootDir
	constants.DefaultRuntimeRootDir = t.TempDir()
	defer func() { constants.DefaultRuntimeRootDir = origRuntimeRoot }()

	k8sImg := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	calicoImg := "example.com/calico:v3.27.4"
	singleAppImg := "example.com/single-app:v1"

	k8sAMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:aaaa0000amd64"
	k8sARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:bbbb0000arm64"
	calicoAMD := "example.com/calico@sha256:11110000amd64"
	calicoARM := "example.com/calico@sha256:22220000arm64"
	singleAppAMD := "example.com/single-app@sha256:33330000amd64"

	mock := &multiArchMockBuildah{
		digestByImgArch: map[string]string{
			k8sImg + "|amd64":       k8sAMD,
			k8sImg + "|arm64":       k8sARM,
			calicoImg + "|amd64":    calicoAMD,
			calicoImg + "|arm64":    calicoARM,
			singleAppImg + "|amd64": singleAppAMD, // single-arch app without arm64
		},
	}

	cluster := &v2.Cluster{
		TypeMeta: metav1.TypeMeta{
			APIVersion: v2.SchemeGroupVersion.String(),
			Kind:       constants.Cluster,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "scale-backfill-test",
		},
		Spec: v2.ClusterSpec{
			Image: v2.ImageList{k8sImg, calicoImg, singleAppImg},
			Env:   []string{"SPEC_ONLY=spec-val", "SHARED_ENV=from-spec"},
			Hosts: []v2.Host{
				{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
			},
		},
		Status: v2.ClusterStatus{
			Mounts: []v2.MountImage{
				{
					Name:       "k8s-amd64",
					Type:       v2.RootfsImage,
					ImageName:  k8sImg,
					Arch:       "amd64",
					MountPoint: "/mnt/k8s-amd64",
					Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
				},
				{
					Name:       "calico-amd64",
					Type:       v2.AppImage,
					ImageName:  calicoImg,
					Arch:       "", // legacy single-arch app mount
					MountPoint: "/mnt/calico-amd64",
					Env: map[string]string{
						"ARCH_MARKER": "amd64",
						"CALICO_MTU":  "1440",
						"SHARED_ENV":  "from-existing",
					},
				},
				{
					Name:       "single-app-amd64",
					Type:       v2.AppImage,
					ImageName:  singleAppImg,
					Arch:       "amd64",
					MountPoint: "/mnt/single-app-amd64",
				},
			},
		},
	}

	detectFn := func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
		m := make(map[string]string, len(hosts))
		for _, h := range hosts {
			if h == "10.0.0.1:22" {
				m[h] = "amd64"
			} else {
				m[h] = "arm64"
			}
		}
		return m, []string{"arm64"}, nil
	}

	var run1Mirrored []v2.MountImage
	sp := &ScaleProcessor{
		maintenanceContext: context.Background(),
		ClusterFile:        &stubClusterFile{cluster: cluster},
		Buildah:            mock,
		NodesToJoin:        []string{"10.0.0.2:22"},
		IsScaleUp:          true,
		detectHostsArchFn:  detectFn,
		mirrorRegistryFn: func(_ *v2.Cluster, mounts []v2.MountImage) error {
			run1Mirrored = append(run1Mirrored, mounts...)
			return errors.New("temporary registry port 5050 unreachable")
		},
	}

	if err := sp.PreProcess(cluster); err != nil {
		t.Fatalf("PreProcess failed: %v", err)
	}

	// calico must now have BOTH amd64 (normalized from legacy "") and arm64 mounts persisted in Status.Mounts.
	calicoMounts := findMountsByImageName(cluster.Status.Mounts, calicoImg)
	if len(calicoMounts) != 2 {
		t.Fatalf("expected 2 calico mounts (amd64 + arm64), got %+v", calicoMounts)
	}
	if calicoMounts[0].Arch != "amd64" || calicoMounts[1].Arch != "arm64" {
		t.Fatalf("expected calico archs [amd64 arm64], got %+v", calicoMounts)
	}
	// Verify ENV precedence: new arch OCI default (ARCH_MARKER=arm64) must NOT be overwritten
	// by old arch (amd64), user extra env (CALICO_MTU=1440) is preserved, and specEnv wins highest priority.
	armEnv := calicoMounts[1].Env
	if armEnv["ARCH_MARKER"] != "arm64" {
		t.Fatalf("expected backfilled arm64 ARCH_MARKER=arm64 (not overwritten by amd64), got %+v", armEnv)
	}
	if armEnv["CALICO_MTU"] != "1440" {
		t.Fatalf("expected backfilled arm64 calico mount to preserve user env CALICO_MTU=1440, got %+v", armEnv)
	}
	if armEnv["SPEC_ONLY"] != "spec-val" || armEnv["SHARED_ENV"] != "from-spec" {
		t.Fatalf("expected specEnv highest priority on backfilled arm64 mount, got %+v", armEnv)
	}

	// Verify Clusterfile persistence on disk contains both archs for rootfs and calico.
	clusterPath := constants.Clusterfile(cluster.Name)
	persistedCF := clusterfile.NewClusterFile(clusterPath)
	if err := persistedCF.Process(); err != nil {
		t.Fatalf("failed to load persisted Clusterfile %s: %v", clusterPath, err)
	}
	persistedCluster := persistedCF.GetCluster()
	persistedCalico := findMountsByImageName(persistedCluster.Status.Mounts, calicoImg)
	if len(persistedCalico) != 2 || persistedCalico[0].Arch != "amd64" || persistedCalico[1].Arch != "arm64" {
		t.Fatalf("expected persisted Clusterfile to retain both calico arch mounts, got %+v", persistedCalico)
	}
	if persistedCalico[1].Env["ARCH_MARKER"] != "arm64" || persistedCalico[1].Env["CALICO_MTU"] != "1440" || persistedCalico[1].Env["SHARED_ENV"] != "from-spec" {
		t.Fatalf("unexpected persisted arm64 calico env in Clusterfile: %+v", persistedCalico[1].Env)
	}

	// single-arch app must gracefully remain at 1 amd64 mount without blocking scale-up.
	singleMounts := findMountsByImageName(cluster.Status.Mounts, singleAppImg)
	if len(singleMounts) != 1 || singleMounts[0].Arch != "amd64" {
		t.Fatalf("expected single-arch app untouched at 1 amd64 mount, got %+v", singleMounts)
	}

	// MountRootfs non-app filter must still exclude all AppImage mounts.
	nonAppMounts, err := sortAndFilterNoneApplicationMounts(cluster)
	if err != nil {
		t.Fatalf("sortAndFilterNoneApplicationMounts failed: %v", err)
	}
	if len(nonAppMounts) != 2 {
		t.Fatalf("expected only 2 rootfs mounts for MountRootfs, got %d: %+v", len(nonAppMounts), nonAppMounts)
	}

	// Run 1: MirrorRegistry fails after Clusterfile has already been persisted.
	if err := sp.MirrorRegistry(cluster); err == nil {
		t.Fatalf("expected simulated MirrorRegistry failure on run 1")
	}
	assertMirrorHasMultiArchCalico := func(stage string, mirrored []v2.MountImage) {
		t.Helper()
		if len(mirrored) != 4 {
			t.Fatalf("%s: expected 4 mounts in MirrorRegistry (2 rootfs + 2 multi-arch calico, excluding single-arch app), got %d: %+v", stage, len(mirrored), mirrored)
		}
		foundAMD, foundARM := false, false
		for _, m := range mirrored {
			if m.ImageName == singleAppImg {
				t.Fatalf("%s: single-arch app should not be included in MirrorRegistry, got %+v", stage, mirrored)
			}
			if m.ImageName == calicoImg && m.Arch == "amd64" {
				foundAMD = true
			}
			if m.ImageName == calicoImg && m.Arch == "arm64" {
				foundARM = true
			}
		}
		if !foundAMD || !foundARM {
			t.Fatalf("%s: expected both calico amd64 and arm64 mounts in MirrorRegistry, got %+v", stage, mirrored)
		}
	}
	assertMirrorHasMultiArchCalico("run1", run1Mirrored)

	// Run 2 (Retry): reload from the persisted Clusterfile into a fresh ScaleProcessor.
	// Even though existingArchs now contains [amd64 arm64] and newAppMounts is nil,
	// retrying MirrorRegistry must still sync the backfilled multi-arch calico mounts.
	retryCF := clusterfile.NewClusterFile(clusterPath)
	if err := retryCF.Process(); err != nil {
		t.Fatalf("retry failed to load persisted Clusterfile: %v", err)
	}
	retryCluster := retryCF.GetCluster()
	var run2Mirrored []v2.MountImage
	spRetry := &ScaleProcessor{
		maintenanceContext: context.Background(),
		ClusterFile:        &stubClusterFile{cluster: retryCluster},
		Buildah:            mock,
		NodesToJoin:        []string{"10.0.0.2:22"},
		IsScaleUp:          true,
		detectHostsArchFn:  detectFn,
		mirrorRegistryFn: func(_ *v2.Cluster, mounts []v2.MountImage) error {
			run2Mirrored = append(run2Mirrored, mounts...)
			return nil
		},
	}

	if err := spRetry.PreProcess(retryCluster); err != nil {
		t.Fatalf("retry PreProcess failed: %v", err)
	}
	if len(spRetry.newAppMounts) != 0 {
		t.Fatalf("expected retry newAppMounts to be empty since Clusterfile already persisted arm64 calico, got %+v", spRetry.newAppMounts)
	}
	if !spRetry.needMirrorRegistry {
		t.Fatalf("expected retry needMirrorRegistry=true on multi-arch cluster")
	}
	if err := spRetry.MirrorRegistry(retryCluster); err != nil {
		t.Fatalf("retry MirrorRegistry failed: %v", err)
	}
	assertMirrorHasMultiArchCalico("retry", run2Mirrored)
}

func TestInstallProcessorForceOverrideSameTagRootfs(t *testing.T) {
	k8s135 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	k8s135AMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000amd64"
	k8s135ARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000arm64"

	newCluster := func() *v2.Cluster {
		c := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8s135},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:       "old-rootfs-amd64",
						Type:       v2.RootfsImage,
						ImageName:  k8s135,
						Arch:       "amd64",
						MountPoint: "/mnt/old-amd64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.35.12"},
						Env: map[string]string{
							v2.ImageCRIEndpointSysKey: "/run/sealos-containerd/containerd.sock",
							"criData":                 "/data/custom-containerd",
							"registryPort":            "5050",
							"sandboxImage":            "sealos.hub:5000/pause:3.9-old",
						},
					},
					{
						Name:       "old-rootfs-arm64",
						Type:       v2.RootfsImage,
						ImageName:  k8s135,
						Arch:       "arm64",
						MountPoint: "/mnt/old-arm64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.35.12"},
						Env: map[string]string{
							v2.ImageCRIEndpointSysKey: "/run/sealos-containerd/containerd.sock",
							"criData":                 "/data/custom-containerd",
							"registryPort":            "5050",
							"sandboxImage":            "sealos.hub:5000/pause:3.9-old",
						},
					},
				},
			},
		}
		c.Name = "force-override-rootfs-test"
		return c
	}

	t.Run("success_preserves_allowlisted_env_updates_sandbox_and_cleans_old_after_upgrade", func(t *testing.T) {
		prevOverride := ForceOverride
		ForceOverride = true
		defer func() { ForceOverride = prevOverride }()

		cluster := newCluster()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64", "sandboxImage=sealos.hub:5000/pause:3.10.1"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64", "sandboxImage=sealos.hub:5000/pause:3.10.1"),
				k8s135ARM: makeRootfsInspectOutput("v1.35.12", "arm64", "sandboxImage=sealos.hub:5000/pause:3.10.1"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}

		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		// Before UpgradeIfNeed succeeds, old containers MUST NOT have been deleted
		// and both old + new mounts must coexist in Status.Mounts.
		if len(mock.deletedNames) != 0 {
			t.Fatalf("old containers must not be deleted during PreProcess, deleted=%v", mock.deletedNames)
		}
		if len(cluster.Status.Mounts) != 4 {
			t.Fatalf("expected 4 mounts (2 old + 2 new) before UpgradeIfNeed, got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
		}
		if len(ip.NewMounts) != 2 {
			t.Fatalf("expected 2 new mounts, got %+v", ip.NewMounts)
		}
		for _, m := range ip.NewMounts {
			if m.Env[v2.ImageCRIEndpointSysKey] != "/run/sealos-containerd/containerd.sock" ||
				m.Env["criData"] != "/data/custom-containerd" ||
				m.Env["registryPort"] != "5050" {
				t.Fatalf("instance-level env not preserved on %s mount: %+v", m.Arch, m.Env)
			}
			if m.Env["sandboxImage"] != "sealos.hub:5000/pause:3.10.1" {
				t.Fatalf("sandboxImage should use new image default, got %q", m.Env["sandboxImage"])
			}
		}

		rtStub := &stubUpgradeRuntime{}
		ip.Runtime = rtStub
		if err := ip.UpgradeIfNeed(cluster); err != nil {
			t.Fatalf("UpgradeIfNeed failed: %v", err)
		}
		if len(cluster.Status.Mounts) != 2 {
			t.Fatalf("expected 2 mounts after UpgradeIfNeed replacement, got %d: %+v", len(cluster.Status.Mounts), cluster.Status.Mounts)
		}
		for _, m := range cluster.Status.Mounts {
			if m.Name == "old-rootfs-amd64" || m.Name == "old-rootfs-arm64" {
				t.Fatalf("old mount %s was not replaced: %+v", m.Name, cluster.Status.Mounts)
			}
		}
		if !reflect.DeepEqual([]string(cluster.Spec.Image), []string{k8s135}) {
			t.Fatalf("Spec.Image must retain %s after same-tag override, got %v", k8s135, cluster.Spec.Image)
		}
		if !reflect.DeepEqual(mock.deletedNames, []string{"old-rootfs-amd64", "old-rootfs-arm64"}) {
			t.Fatalf("expected old containers cleaned after UpgradeIfNeed, deleted=%v", mock.deletedNames)
		}
	})

	t.Run("mid_mount_failure_rolls_back_new_only_and_keeps_old_intact", func(t *testing.T) {
		prevOverride := ForceOverride
		ForceOverride = true
		defer func() { ForceOverride = prevOverride }()

		cluster := newCluster()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			createErrByRef: map[string]error{
				k8s135ARM: errors.New("arm64 container create failed"),
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}

		err := ip.PreProcess(cluster)
		if err == nil || !strings.Contains(err.Error(), "arm64 container create failed") {
			t.Fatalf("expected arm64 create failure, got %v", err)
		}
		// Only the newly created amd64 container may be deleted; old containers must never be touched.
		if len(mock.createdNames) != 1 || !reflect.DeepEqual(mock.deletedNames, mock.createdNames) {
			t.Fatalf("expected rollback of new container only: created=%v deleted=%v", mock.createdNames, mock.deletedNames)
		}
		if len(cluster.Status.Mounts) != 2 ||
			cluster.Status.Mounts[0].Name != "old-rootfs-amd64" ||
			cluster.Status.Mounts[1].Name != "old-rootfs-arm64" {
			t.Fatalf("existing mounts must remain 100%% intact on rollback: %+v", cluster.Status.Mounts)
		}
		if !reflect.DeepEqual([]string(cluster.Spec.Image), []string{k8s135}) {
			t.Fatalf("Spec.Image must remain untouched on rollback: %v", cluster.Spec.Image)
		}
	})
}

func TestInstallProcessorEnsureHostArchsFailClosedAndRegistryNode(t *testing.T) {
	k8s134 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13"
	k8s135 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	k8s135AMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000amd64"
	k8s135ARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000arm64"

	newClusterWithDedicatedRegistry := func() *v2.Cluster {
		c := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8s134},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.3:22"}, Roles: []string{v2.REGISTRY}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:       "old-rootfs-amd64",
						Type:       v2.RootfsImage,
						ImageName:  k8s134,
						Arch:       "amd64",
						MountPoint: "/mnt/old-amd64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.34.13"},
					},
				},
			},
		}
		c.Name = "registry-arch-probe-test"
		return c
	}

	t.Run("transient_resolve_failure_still_fails_closed_in_ensureHostArchs", func(t *testing.T) {
		cluster := newClusterWithDedicatedRegistry()
		mock := &multiArchMockBuildah{
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135: makeRootfsInspectOutput("v1.35.12", "amd64"),
			},
		}
		var probeCalls [][]string
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
				probeCalls = append(probeCalls, append([]string(nil), hosts...))
				return nil, nil, errors.New("ssh timeout on registry node 10.0.0.3:22")
			},
		}

		err := ip.PreProcess(cluster)
		if err == nil || !strings.Contains(err.Error(), "ssh timeout on registry node 10.0.0.3:22") {
			t.Fatalf("expected fail-closed error even when fallback arch is single amd64, got %v", err)
		}
		if len(probeCalls) != 2 {
			t.Fatalf("expected 2 probe attempts (resolveClusterArchs + ensureHostArchsForRootfsUpgrade), got %d", len(probeCalls))
		}
		for i, hosts := range probeCalls {
			if !reflect.DeepEqual(hosts, []string{"10.0.0.1:22", "10.0.0.3:22"}) {
				t.Fatalf("probe call %d missing dedicated registry host: %v", i, hosts)
			}
		}
		if len(mock.pulledRefs) != 0 || len(mock.createdRefs) != 0 {
			t.Fatalf("must not pull or create containers when probe fails closed")
		}
	})

	t.Run("recovery_probe_discovers_arm64_registry_node_and_merges_arch", func(t *testing.T) {
		cluster := newClusterWithDedicatedRegistry()
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135ARM: makeRootfsInspectOutput("v1.35.12", "arm64"),
			},
		}
		calls := 0
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, hosts []string) (map[string]string, []string, error) {
				calls++
				if calls == 1 {
					return nil, nil, errors.New("transient ssh glitch")
				}
				return map[string]string{
					"10.0.0.1:22": "amd64",
					"10.0.0.3:22": "arm64",
				}, []string{"amd64", "arm64"}, nil
			},
		}

		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed: %v", err)
		}
		if !reflect.DeepEqual(ip.clusterArchs, []string{"amd64", "arm64"}) {
			t.Fatalf("expected arm64 from registry node merged into clusterArchs, got %v", ip.clusterArchs)
		}
		if len(ip.NewMounts) != 2 || ip.NewMounts[0].Arch != "amd64" || ip.NewMounts[1].Arch != "arm64" {
			t.Fatalf("expected both amd64 and arm64 rootfs mounts, got %+v", ip.NewMounts)
		}
	})
}

func TestMergeRootfsUpgradeEnvAllowlist(t *testing.T) {
	imageDefaults := map[string]string{
		v2.ImageKubeVersionEnvSysKey: "v1.35.12",
		v2.ImageCRIEndpointSysKey:    "/run/default/containerd.sock",
		v2.ImageImageEndpointSysKey:  "/var/run/new-image-cri-shim.sock",
		"sandboxImage":               "sealos.hub:5000/pause:3.10.1",
		"criData":                    "/var/lib/default-containerd",
		"registryPort":               "5000",
	}
	existingRootfsEnv := map[string]string{
		v2.ImageKubeVersionEnvSysKey: "v1.34.13",
		v2.ImageCRIEndpointSysKey:    "/run/sealos-containerd/containerd.sock",
		v2.ImageImageEndpointSysKey:  "/var/run/old-image-cri-shim.sock",
		"sandboxImage":               "sealos.hub:5000/pause:3.9",
		"criData":                    "/data/custom-containerd",
		"registryPort":               "5050",
		"defaultVIP":                 "10.103.97.9",
		"disableApparmor":            "true",
		"OLD_IMAGE_ONLY_DEFAULT":     "should-not-carry-over",
	}
	specEnv := map[string]string{
		"registryPort": "5060",
	}
	extraEnvs := map[string]string{
		"defaultVIP": "10.103.97.10",
	}

	got := mergeRootfsUpgradeEnv(imageDefaults, existingRootfsEnv, specEnv, extraEnvs, "v1.35.12")

	if got["sandboxImage"] != "sealos.hub:5000/pause:3.10.1" {
		t.Fatalf("sandboxImage must come from new imageDefaults, got %q", got["sandboxImage"])
	}
	if got[v2.ImageImageEndpointSysKey] != "/var/run/new-image-cri-shim.sock" {
		t.Fatalf("SEALOS_SYS_IMAGE_ENDPOINT must come from new imageDefaults, got %q", got[v2.ImageImageEndpointSysKey])
	}
	if got[v2.ImageKubeVersionEnvSysKey] != "v1.35.12" {
		t.Fatalf("SEALOS_SYS_KUBE_VERSION must be updated to v1.35.12, got %q", got[v2.ImageKubeVersionEnvSysKey])
	}
	if _, leaked := got["OLD_IMAGE_ONLY_DEFAULT"]; leaked {
		t.Fatalf("non-allowlisted key OLD_IMAGE_ONLY_DEFAULT must not be inherited: %+v", got)
	}
	if got[v2.ImageCRIEndpointSysKey] != "/run/sealos-containerd/containerd.sock" {
		t.Fatalf("SEALOS_SYS_CRI_ENDPOINT must be preserved from existing rootfs, got %q", got[v2.ImageCRIEndpointSysKey])
	}
	if got["criData"] != "/data/custom-containerd" {
		t.Fatalf("criData must be preserved from existing rootfs, got %q", got["criData"])
	}
	if got["disableApparmor"] != "true" {
		t.Fatalf("disableApparmor must be preserved from existing rootfs, got %q", got["disableApparmor"])
	}
	if got["registryPort"] != "5060" {
		t.Fatalf("specEnv must override preserved existing rootfs env, got %q", got["registryPort"])
	}
	if got["defaultVIP"] != "10.103.97.10" {
		t.Fatalf("extraEnvs must have highest precedence, got %q", got["defaultVIP"])
	}
}

func TestInstallProcessorRootfsValidationEdgeCases(t *testing.T) {
	k8s134 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13"
	k8s135 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	k8s136 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"

	t.Run("reject_multiple_different_rootfs_images_in_single_command", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8s134},
				Hosts: []v2.Host{{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}}},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:      "old-amd64",
						Type:      v2.RootfsImage,
						ImageName: k8s134,
						Arch:      "amd64",
						Labels:    map[string]string{v2.ImageKubeVersionKey: "v1.34.13"},
					},
				},
			},
		}
		cluster.Name = "multi-rootfs-reject-test"
		mock := &multiArchMockBuildah{
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135: makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s136: makeRootfsInspectOutput("v1.36.8", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135, k8s136},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64"}, []string{"amd64"}, nil
			},
		}

		err := ip.PreProcess(cluster)
		if err == nil || !strings.Contains(err.Error(), "multiple different RootfsImages") {
			t.Fatalf("expected error rejecting multiple different RootfsImages, got %v", err)
		}
		if len(mock.pulledRefs) != 0 || len(mock.createdRefs) != 0 {
			t.Fatalf("must fail before pull/create: pulled=%v created=%v", mock.pulledRefs, mock.createdRefs)
		}
	})

	t.Run("validate_against_all_existing_rootfs_mounts_catching_mismatch", func(t *testing.T) {
		// amd64 is at v1.35.12 (valid to upgrade to v1.36.8), but arm64 is still at v1.34.13
		// (skipping v1.35 to v1.36 must be caught!).
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8s135, k8s134},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:      "old-amd64",
						Type:      v2.RootfsImage,
						ImageName: k8s135,
						Arch:      "amd64",
						Labels:    map[string]string{v2.ImageKubeVersionKey: "v1.35.12"},
					},
					{
						Name:      "old-arm64",
						Type:      v2.RootfsImage,
						ImageName: k8s134,
						Arch:      "arm64",
						Labels:    map[string]string{v2.ImageKubeVersionKey: "v1.34.13"},
					},
				},
			},
		}
		cluster.Name = "heterogeneous-version-check-test"
		mock := &multiArchMockBuildah{
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s136: makeRootfsInspectOutput("v1.36.8", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s136},
		}

		err := ip.PreProcess(cluster)
		if err == nil || !strings.Contains(err.Error(), "more than one minor") {
			t.Fatalf("expected minor-skip error from arm64 mount v1.34.13 -> v1.36.8, got %v", err)
		}
		if len(mock.pulledRefs) != 0 || len(mock.createdRefs) != 0 {
			t.Fatalf("must fail before pull/create: pulled=%v created=%v", mock.pulledRefs, mock.createdRefs)
		}
	})
}

func TestInstallProcessorInspectMissingTriggersPlatformPullFallback(t *testing.T) {
	k8s134 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13"
	k8s135 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	k8s135AMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000amd64"
	k8s135ARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000arm64"

	t.Run("multi_arch_uncached_image_pulls_platform_digest_for_inspect", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8s134},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{Name: "old-amd", Type: v2.RootfsImage, ImageName: k8s134, Arch: "amd64", Labels: map[string]string{v2.ImageKubeVersionKey: "v1.34.13"}},
					{Name: "old-arm", Type: v2.RootfsImage, ImageName: k8s134, Arch: "arm64", Labels: map[string]string{v2.ImageKubeVersionKey: "v1.34.13"}},
				},
			},
		}
		cluster.Name = "multi-arch-pull-fallback"
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			inspectErrByRef: map[string]error{
				k8s135: errors.New("image not found locally"),
			},
			requirePullBeforeInspect: map[string]bool{
				k8s135AMD: true,
				k8s135ARM: true,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135ARM: makeRootfsInspectOutput("v1.35.12", "arm64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}

		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed on uncached multi-arch image: %v", err)
		}
		if len(mock.pulledRefs) == 0 || mock.pulledRefs[0] != k8s135AMD {
			t.Fatalf("expected initial inspect fallback to pull platform digest %s, got pulledRefs=%v", k8s135AMD, mock.pulledRefs)
		}
		if len(ip.NewMounts) != 2 {
			t.Fatalf("expected 2 mounts after platform pull fallback, got %+v", ip.NewMounts)
		}
	})

	t.Run("cross_arch_single_arch_uncached_image_pulls_target_platform_digest", func(t *testing.T) {
		targetArch := "arm64"
		targetDigest := k8s135ARM
		if runtime.GOARCH == "arm64" {
			targetArch = "amd64"
			targetDigest = k8s135AMD
		}
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: v2.ImageList{k8s134},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{Name: "old-target", Type: v2.RootfsImage, ImageName: k8s134, Arch: targetArch, Labels: map[string]string{v2.ImageKubeVersionKey: "v1.34.13"}},
				},
			},
		}
		cluster.Name = "cross-arch-pull-fallback"
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|" + targetArch: targetDigest,
			},
			inspectErrByRef: map[string]error{
				k8s135: errors.New("image not found locally"),
			},
			requirePullBeforeInspect: map[string]bool{
				targetDigest: true,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				targetDigest: makeRootfsInspectOutput("v1.35.12", targetArch),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: cluster},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": targetArch}, []string{targetArch}, nil
			},
		}

		if err := ip.PreProcess(cluster); err != nil {
			t.Fatalf("PreProcess failed on uncached cross-arch image (%s): %v", targetArch, err)
		}
		if len(mock.pulledRefs) == 0 || mock.pulledRefs[0] != targetDigest || mock.pulledArchs[0] != targetArch {
			t.Fatalf("expected cross-arch pull of %s (%s), got refs=%v archs=%v", targetDigest, targetArch, mock.pulledRefs, mock.pulledArchs)
		}
		if len(ip.NewMounts) != 1 || ip.NewMounts[0].Arch != targetArch {
			t.Fatalf("expected 1 %s mount, got %+v", targetArch, ip.NewMounts)
		}
	})
}

func TestInstallProcessorPreProcessRollbackRestoresSpecImage(t *testing.T) {
	k8s134 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13"
	k8s135 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	k8s136 := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8"
	k8s135AMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000amd64"
	k8s135ARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000arm64"
	calicoImg := "example.com/calico:v3.29.0"

	newCurrentCluster := func(kubeVer, imgName string, extraImages ...string) *v2.Cluster {
		imgs := append(v2.ImageList{imgName}, extraImages...)
		c := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Image: imgs,
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
					{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Name:       "curr-rootfs-amd64",
						Type:       v2.RootfsImage,
						ImageName:  imgName,
						Arch:       "amd64",
						MountPoint: "/mnt/curr-amd64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: kubeVer},
					},
					{
						Name:       "curr-rootfs-arm64",
						Type:       v2.RootfsImage,
						ImageName:  imgName,
						Arch:       "arm64",
						MountPoint: "/mnt/curr-arm64",
						Labels:     map[string]string{v2.ImageKubeVersionKey: kubeVer},
					},
				},
			},
		}
		c.Name = "spec-image-rollback-test"
		return c
	}

	t.Run("reject_minor_skip_v134_to_v136_restores_spec_image", func(t *testing.T) {
		current := newCurrentCluster("v1.34.13", k8s134, calicoImg)
		// Simulate pkg/apply/run.go mutating ClusterDesired.Spec.Image before InstallProcessor runs.
		desired := current.DeepCopy()
		desired.SetNewImages([]string{k8s136})

		mock := &multiArchMockBuildah{
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s136: makeRootfsInspectOutput("v1.36.8", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: current},
			Buildah:            mock,
			NewImages:          []string{k8s136},
		}

		err := ip.PreProcess(desired)
		if err == nil || !strings.Contains(err.Error(), "more than one minor") {
			t.Fatalf("expected minor-skip error, got %v", err)
		}
		for _, img := range desired.Spec.Image {
			if img == k8s136 {
				t.Fatalf("rejected image %s leaked into desired.Spec.Image: %v", k8s136, desired.Spec.Image)
			}
		}
		if !reflect.DeepEqual(desired.Spec.Image, current.Spec.Image) {
			t.Fatalf("desired.Spec.Image = %v, want %v", desired.Spec.Image, current.Spec.Image)
		}
		if len(ip.NewMounts) != 0 {
			t.Fatalf("expected empty NewMounts on rollback, got %+v", ip.NewMounts)
		}
		if len(desired.Status.Mounts) != 2 {
			t.Fatalf("expected original 2 mounts preserved, got %+v", desired.Status.Mounts)
		}
	})

	t.Run("reject_downgrade_v136_to_v135_restores_spec_image", func(t *testing.T) {
		current := newCurrentCluster("v1.36.8", k8s136)
		desired := current.DeepCopy()
		desired.SetNewImages([]string{k8s135})

		mock := &multiArchMockBuildah{
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135: makeRootfsInspectOutput("v1.35.12", "amd64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: current},
			Buildah:            mock,
			NewImages:          []string{k8s135},
		}

		err := ip.PreProcess(desired)
		if err == nil || !strings.Contains(err.Error(), "older version") {
			t.Fatalf("expected downgrade error, got %v", err)
		}
		for _, img := range desired.Spec.Image {
			if img == k8s135 {
				t.Fatalf("rejected downgrade image %s leaked into desired.Spec.Image: %v", k8s135, desired.Spec.Image)
			}
		}
		if !reflect.DeepEqual(desired.Spec.Image, current.Spec.Image) {
			t.Fatalf("desired.Spec.Image = %v, want %v", desired.Spec.Image, current.Spec.Image)
		}
	})

	t.Run("success_path_keeps_new_image_in_desired_spec_image", func(t *testing.T) {
		current := newCurrentCluster("v1.34.13", k8s134)
		desired := current.DeepCopy()
		desired.SetNewImages([]string{k8s135})

		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				k8s135 + "|amd64": k8s135AMD,
				k8s135 + "|arm64": k8s135ARM,
			},
			inspectOutByRef: map[string]*buildah.InspectOutput{
				k8s135:    makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135AMD: makeRootfsInspectOutput("v1.35.12", "amd64"),
				k8s135ARM: makeRootfsInspectOutput("v1.35.12", "arm64"),
			},
		}
		ip := &InstallProcessor{
			maintenanceContext: context.Background(),
			ClusterFile:        &stubClusterFile{cluster: current},
			Buildah:            mock,
			NewImages:          []string{k8s135},
			detectHostsArchFn: func(_ *v2.Cluster, _ []string) (map[string]string, []string, error) {
				return map[string]string{"10.0.0.1:22": "amd64", "10.0.0.2:22": "arm64"}, []string{"amd64", "arm64"}, nil
			},
		}

		if err := ip.PreProcess(desired); err != nil {
			t.Fatalf("PreProcess failed on valid upgrade: %v", err)
		}
		wantDesired := v2.ImageList{k8s134, k8s135}
		if !reflect.DeepEqual(desired.Spec.Image, wantDesired) {
			t.Fatalf("desired.Spec.Image = %v, want %v", desired.Spec.Image, wantDesired)
		}
		if !reflect.DeepEqual(current.Spec.Image, v2.ImageList{k8s134}) {
			t.Fatalf("current.Spec.Image must remain untouched, got %v", current.Spec.Image)
		}
	})
}

func TestInspectOrPullImageForArchsPropagatesPullError(t *testing.T) {
	img := "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12"
	imgAMD := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000amd64"
	imgARM := "ghcr.io/pokitpeng/sealos-k8s/kubernetes@sha256:13500000arm64"

	t.Run("single_arch_host_pull_error_propagated", func(t *testing.T) {
		authErr := errors.New("unauthorized: authentication required")
		mock := &multiArchMockBuildah{
			inspectErrByRef: map[string]error{
				img: errors.New("image not found locally"),
			},
			pullErrByRef: map[string]error{
				img: authErr,
			},
		}
		_, err := inspectOrPullImageForArchs(mock, img, []string{runtime.GOARCH})
		if err == nil {
			t.Fatalf("expected error, got nil")
		}
		if !errors.Is(err, authErr) {
			t.Fatalf("expected wrapped pullErr %v, got %v", authErr, err)
		}
		if !strings.Contains(err.Error(), "unauthorized: authentication required") || !strings.Contains(err.Error(), "image not found locally") {
			t.Fatalf("error %q should include both pull error and local inspect context", err.Error())
		}
	})

	t.Run("multi_arch_pull_error_propagated", func(t *testing.T) {
		tlsErr := errors.New("x509: certificate signed by unknown authority")
		mock := &multiArchMockBuildah{
			digestByImgArch: map[string]string{
				img + "|amd64": imgAMD,
				img + "|arm64": imgARM,
			},
			inspectErrByRef: map[string]error{
				img:    errors.New("image not found locally"),
				imgAMD: errors.New("image not found locally"),
				imgARM: errors.New("image not found locally"),
			},
			pullErrByRef: map[string]error{
				imgAMD: tlsErr,
				imgARM: tlsErr,
				img:    tlsErr,
			},
		}
		_, err := inspectOrPullImageForArchs(mock, img, []string{"amd64", "arm64"})
		if err == nil {
			t.Fatalf("expected error, got nil")
		}
		if !errors.Is(err, tlsErr) {
			t.Fatalf("expected wrapped pullErr %v, got %v", tlsErr, err)
		}
		if !strings.Contains(err.Error(), "x509: certificate signed by unknown authority") {
			t.Fatalf("error %q missing TLS pull error", err.Error())
		}
	})
}
