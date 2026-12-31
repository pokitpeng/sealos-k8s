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

package rootfs

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/exec"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

type mockRootfsExecer struct {
	exec.Interface
	mu         sync.Mutex
	archByHost map[string]string
	asyncCmds  map[string][]string
	copied     map[string][]string
}

func (m *mockRootfsExecer) Cmd(host string, command string) ([]byte, error) {
	if command == "uname -m" {
		if arch, ok := m.archByHost[host]; ok {
			return []byte(arch + "\n"), nil
		}
		return nil, fmt.Errorf("unknown host %s", host)
	}
	return []byte(""), nil
}

func (m *mockRootfsExecer) CmdAsync(host string, commands ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.asyncCmds == nil {
		m.asyncCmds = make(map[string][]string)
	}
	m.asyncCmds[host] = append(m.asyncCmds[host], commands...)
	return nil
}

func (m *mockRootfsExecer) Copy(host string, src, dst string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.copied == nil {
		m.copied = make(map[string][]string)
	}
	m.copied[host] = append(m.copied[host], src+"->"+dst)
	return nil
}

func TestMountRootfsDistributesOnlyMatchingArchPerHost(t *testing.T) {
	amdDir := t.TempDir()
	armDir := t.TempDir()
	patchAMDDir := t.TempDir()
	patchARMDir := t.TempDir()
	appDir := t.TempDir()

	for _, dir := range []string{amdDir, armDir, patchAMDDir, patchARMDir, appDir} {
		if err := os.MkdirAll(filepath.Join(dir, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	mounts := []v2.MountImage{
		{
			Name:       "rootfs-amd64",
			Type:       v2.RootfsImage,
			ImageName:  "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:       "amd64",
			MountPoint: amdDir,
			Env:        map[string]string{"ARCH_ENV": "amd64-val"},
			Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
		},
		{
			Name:       "rootfs-arm64",
			Type:       v2.RootfsImage,
			ImageName:  "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:       "arm64",
			MountPoint: armDir,
			Env:        map[string]string{"ARCH_ENV": "arm64-val"},
			Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
		},
		{
			Name:       "patch-amd64",
			Type:       v2.PatchImage,
			ImageName:  "example/patch:v1",
			Arch:       "amd64",
			MountPoint: patchAMDDir,
		},
		{
			Name:       "patch-arm64",
			Type:       v2.PatchImage,
			ImageName:  "example/patch:v1",
			Arch:       "arm64",
			MountPoint: patchARMDir,
		},
		{
			Name:       "app-calico",
			Type:       v2.AppImage,
			ImageName:  "example/calico:v3.29",
			MountPoint: appDir,
		},
	}

	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{
				{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
			},
		},
		Status: v2.ClusterStatus{Mounts: mounts},
	}
	cluster.Name = "mixed-test"

	ex := &mockRootfsExecer{
		archByHost: map[string]string{
			"10.0.0.1:22": "x86_64",
			"10.0.0.2:22": "aarch64",
		},
	}

	var copyMu sync.Mutex
	copiedByHost := make(map[string][]string)

	mounter := &defaultRootfs{
		mounts: mounts,
		execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
			return ex, nil
		},
		copyDirFn: func(_ exec.Interface, host, src, _ string, _ func(fs.DirEntry) bool) error {
			copyMu.Lock()
			copiedByHost[host] = append(copiedByHost[host], src)
			copyMu.Unlock()
			return nil
		},
	}

	if err := mounter.MountRootfs(cluster, []string{"10.0.0.1:22", "10.0.0.2:22"}); err != nil {
		t.Fatalf("MountRootfs failed: %v", err)
	}

	// amd64 master0 gets amdDir, patchAMDDir, and appDir (never armDir/patchARMDir).
	for _, src := range copiedByHost["10.0.0.1:22"] {
		if src == armDir || src == patchARMDir {
			t.Fatalf("amd64 host received arm64 mount dir %s", src)
		}
	}
	if !containsString(copiedByHost["10.0.0.1:22"], amdDir) ||
		!containsString(copiedByHost["10.0.0.1:22"], patchAMDDir) ||
		!containsString(copiedByHost["10.0.0.1:22"], appDir) {
		t.Fatalf("amd64 host missing expected dirs: %v", copiedByHost["10.0.0.1:22"])
	}

	// arm64 worker gets ONLY armDir and patchARMDir (never amdDir/patchAMDDir/appDir).
	if len(copiedByHost["10.0.0.2:22"]) != 2 ||
		!containsString(copiedByHost["10.0.0.2:22"], armDir) ||
		!containsString(copiedByHost["10.0.0.2:22"], patchARMDir) {
		t.Fatalf("arm64 host received unexpected dirs: %v", copiedByHost["10.0.0.2:22"])
	}

	// Verify arch-specific rootfs envs were passed to each host's render command.
	amdCmd := strings.Join(ex.asyncCmds["10.0.0.1:22"], "\n")
	armCmd := strings.Join(ex.asyncCmds["10.0.0.2:22"], "\n")
	if !strings.Contains(amdCmd, "amd64-val") {
		t.Fatalf("expected amd64 host render command to receive amd64-val, got %q", amdCmd)
	}
	if !strings.Contains(armCmd, "arm64-val") {
		t.Fatalf("expected arm64 host render command to receive arm64-val, got %q", armCmd)
	}
}

func TestSyncSealctlSkipsIncompatibleArch(t *testing.T) {
	fakeSealctl := filepath.Join(t.TempDir(), "sealctl")
	if err := os.WriteFile(fakeSealctl, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ex := &mockRootfsExecer{}
	otherArch := "arm64"
	if runtime.GOARCH == "arm64" {
		otherArch = "amd64"
	}

	if err := syncSealctlToRootfsWithArch(ex, "10.0.0.2:22", otherArch, fakeSealctl, "/opt/sealctl"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.copied["10.0.0.2:22"]) != 0 {
		t.Fatalf("sealctl must NEVER be copied to incompatible arch %s, copied: %v", otherArch, ex.copied["10.0.0.2:22"])
	}
}

func TestMountRootfsErrorsWhenHostArchHasNoMatchingRootfs(t *testing.T) {
	amdDir := t.TempDir()
	mounts := []v2.MountImage{
		{
			Name:       "rootfs-amd64",
			Type:       v2.RootfsImage,
			ImageName:  "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:       "amd64",
			MountPoint: amdDir,
			Labels:     map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
		},
	}
	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}}},
		},
		Status: v2.ClusterStatus{Mounts: mounts},
	}
	cluster.Name = "missing-arch-test"

	ex := &mockRootfsExecer{archByHost: map[string]string{"10.0.0.2:22": "aarch64"}}
	mounter := &defaultRootfs{
		mounts: mounts,
		execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
			return ex, nil
		},
		copyDirFn: func(_ exec.Interface, _, _, _ string, _ func(fs.DirEntry) bool) error {
			return nil
		},
	}

	err := mounter.MountRootfs(cluster, []string{"10.0.0.2:22"})
	if err == nil || !strings.Contains(err.Error(), "arm64") {
		t.Fatalf("expected missing arch error for arm64 host, got %v", err)
	}
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

func TestMountRootfsDeduplicatesMultiArchAppImageForMaster0(t *testing.T) {
	for _, tc := range []struct {
		name              string
		master0Uname      string
		wantAppDirName    string
		wantCalicoCtrName string
	}{
		{name: "amd64_master0_picks_amd64_app", master0Uname: "x86_64", wantAppDirName: "amd64", wantCalicoCtrName: "calico-amd64"},
		{name: "arm64_master0_picks_arm64_app", master0Uname: "aarch64", wantAppDirName: "arm64", wantCalicoCtrName: "calico-arm64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calicoAMDDir := filepath.Join(t.TempDir(), "amd64")
			calicoARMDir := filepath.Join(t.TempDir(), "arm64")
			singleAppDir := filepath.Join(t.TempDir(), "single-amd64")
			for _, dir := range []string{calicoAMDDir, calicoARMDir, singleAppDir} {
				if err := os.MkdirAll(filepath.Join(dir, "etc"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			appMounts := []v2.MountImage{
				{
					Name:       "calico-amd64",
					Type:       v2.AppImage,
					ImageName:  "example.com/calico:v3.27.4",
					Arch:       "amd64",
					MountPoint: calicoAMDDir,
				},
				{
					Name:       "calico-arm64",
					Type:       v2.AppImage,
					ImageName:  "example.com/calico:v3.27.4",
					Arch:       "arm64",
					MountPoint: calicoARMDir,
				},
				{
					Name:       "openebs-amd64",
					Type:       v2.AppImage,
					ImageName:  "example.com/openebs:v4.0",
					Arch:       "amd64",
					MountPoint: singleAppDir,
				},
			}

			cluster := &v2.Cluster{
				Spec: v2.ClusterSpec{
					Hosts: []v2.Host{
						{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
						{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
					},
				},
				Status: v2.ClusterStatus{
					Mounts: append([]v2.MountImage{
						{
							Name:      "rootfs-amd64",
							Type:      v2.RootfsImage,
							ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
							Arch:      "amd64",
							Labels:    map[string]string{v2.ImageKubeVersionKey: "v1.36.8"},
						},
					}, appMounts...),
				},
			}
			cluster.Name = "app-dedup-test"

			ex := &mockRootfsExecer{
				archByHost: map[string]string{
					"10.0.0.1:22": tc.master0Uname,
				},
			}

			var copyMu sync.Mutex
			copiedByHost := make(map[string][]string)
			copiedDstByHostAndSrc := make(map[string]map[string]string)
			mounter := &defaultRootfs{
				mounts: appMounts,
				execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
					return ex, nil
				},
				copyDirFn: func(_ exec.Interface, host, src, dst string, _ func(fs.DirEntry) bool) error {
					copyMu.Lock()
					copiedByHost[host] = append(copiedByHost[host], src)
					if copiedDstByHostAndSrc[host] == nil {
						copiedDstByHostAndSrc[host] = make(map[string]string)
					}
					copiedDstByHostAndSrc[host][src] = dst
					copyMu.Unlock()
					return nil
				},
			}

			if err := mounter.MountRootfs(cluster, []string{"10.0.0.1:22", "10.0.0.2:22"}); err != nil {
				t.Fatalf("MountRootfs failed: %v", err)
			}

			wantCalicoDir := calicoAMDDir
			unwantedCalicoDir := calicoARMDir
			if tc.wantAppDirName == "arm64" {
				wantCalicoDir = calicoARMDir
				unwantedCalicoDir = calicoAMDDir
			}

			masterCopies := copiedByHost["10.0.0.1:22"]
			if len(masterCopies) != 2 {
				t.Fatalf("expected exactly 2 app dirs copied to master0 (matching calico + single-arch openebs), got %d: %v", len(masterCopies), masterCopies)
			}
			if !containsString(masterCopies, wantCalicoDir) || containsString(masterCopies, unwantedCalicoDir) {
				t.Fatalf("master0 received wrong calico arch dir: got %v, want %s (not %s)", masterCopies, wantCalicoDir, unwantedCalicoDir)
			}
			if !containsString(masterCopies, singleAppDir) {
				t.Fatalf("master0 missing single-arch fallback app dir %s, got %v", singleAppDir, masterCopies)
			}
			wantCalicoDst := constants.GetAppWorkDir(cluster.Name, tc.wantCalicoCtrName)
			if gotDst := copiedDstByHostAndSrc["10.0.0.1:22"][wantCalicoDir]; gotDst != wantCalicoDst {
				t.Fatalf("master0 calico copy dst = %q, want %q", gotDst, wantCalicoDst)
			}
			wantSingleAppDst := constants.GetAppWorkDir(cluster.Name, "openebs-amd64")
			if gotDst := copiedDstByHostAndSrc["10.0.0.1:22"][singleAppDir]; gotDst != wantSingleAppDst {
				t.Fatalf("master0 single-arch app copy dst = %q, want %q", gotDst, wantSingleAppDst)
			}
			if len(copiedByHost["10.0.0.2:22"]) != 0 {
				t.Fatalf("worker node should not receive app dirs, got %v", copiedByHost["10.0.0.2:22"])
			}
		})
	}
}
