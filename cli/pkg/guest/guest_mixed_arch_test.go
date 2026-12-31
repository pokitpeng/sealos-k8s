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

package guest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/labring/sealos/pkg/exec"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

type mockGuestExecer struct {
	exec.Interface
	mu         sync.Mutex
	archByHost map[string]string
	executed   map[string][]string
}

func (m *mockGuestExecer) Cmd(host string, command string) ([]byte, error) {
	if command == "uname -m" {
		if arch, ok := m.archByHost[host]; ok {
			return []byte(arch + "\n"), nil
		}
		return nil, fmt.Errorf("unknown host %s", host)
	}
	return []byte(""), nil
}

func (m *mockGuestExecer) CmdAsyncWithContext(_ context.Context, host string, commands ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.executed == nil {
		m.executed = make(map[string][]string)
	}
	m.executed[host] = append(m.executed[host], commands...)
	return nil
}

func (m *mockGuestExecer) CmdAsync(host string, commands ...string) error {
	return m.CmdAsyncWithContext(context.Background(), host, commands...)
}

func TestGuestApplyDeduplicatesMixedArchRootfsAndPatch(t *testing.T) {
	ex := &mockGuestExecer{
		archByHost: map[string]string{
			"10.0.0.1:22": "x86_64",
			"10.0.0.2:22": "aarch64",
		},
	}

	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{
				{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
			},
		},
	}
	cluster.Name = "mixed-guest"

	mounts := []v2.MountImage{
		{
			Name:      "rootfs-amd64",
			Type:      v2.RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "amd64",
			Cmd:       []string{"echo rootfs-amd64"},
		},
		{
			Name:      "rootfs-arm64",
			Type:      v2.RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "arm64",
			Cmd:       []string{"echo rootfs-arm64"},
		},
		{
			Name:      "patch-amd64",
			Type:      v2.PatchImage,
			ImageName: "example/patch:v1",
			Arch:      "amd64",
			Cmd:       []string{"echo patch-amd64"},
		},
		{
			Name:      "patch-arm64",
			Type:      v2.PatchImage,
			ImageName: "example/patch:v1",
			Arch:      "arm64",
			Cmd:       []string{"echo patch-arm64"},
		},
		{
			Name:      "app-cni",
			Type:      v2.AppImage,
			ImageName: "example/cni:v1",
			Cmd:       []string{"kubectl apply -f cni.yaml"},
		},
	}

	mgr := &Default{
		execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
			return ex, nil
		},
	}

	if err := mgr.Apply(cluster, mounts, []string{"10.0.0.1:22", "10.0.0.2:22"}); err != nil {
		t.Fatalf("Guest.Apply failed: %v", err)
	}

	// amd64 master0 should run: rootfs-amd64, patch-amd64, app-cni (3 commands total, zero arm64 commands).
	amdCmds := ex.executed["10.0.0.1:22"]
	if len(amdCmds) != 3 {
		t.Fatalf("expected 3 commands on amd64 master0, got %d: %v", len(amdCmds), amdCmds)
	}
	amdJoined := strings.Join(amdCmds, "\n")
	if !strings.Contains(amdJoined, "rootfs-amd64") || !strings.Contains(amdJoined, "patch-amd64") || !strings.Contains(amdJoined, "kubectl apply -f cni.yaml") {
		t.Fatalf("unexpected commands on amd64 master0: %v", amdCmds)
	}
	if strings.Contains(amdJoined, "arm64") {
		t.Fatalf("amd64 host executed arm64 guest command: %v", amdCmds)
	}

	// arm64 worker should run: rootfs-arm64, patch-arm64 (2 commands total, zero amd64 commands).
	armCmds := ex.executed["10.0.0.2:22"]
	if len(armCmds) != 2 {
		t.Fatalf("expected 2 commands on arm64 worker, got %d: %v", len(armCmds), armCmds)
	}
	armJoined := strings.Join(armCmds, "\n")
	if !strings.Contains(armJoined, "rootfs-arm64") || !strings.Contains(armJoined, "patch-arm64") {
		t.Fatalf("unexpected commands on arm64 worker: %v", armCmds)
	}
	if strings.Contains(armJoined, "amd64") {
		t.Fatalf("arm64 host executed amd64 guest command: %v", armCmds)
	}
}

func TestGuestApplyCustomCommandAppliesToBothArchs(t *testing.T) {
	ex := &mockGuestExecer{
		archByHost: map[string]string{
			"10.0.0.1:22": "amd64",
			"10.0.0.2:22": "arm64",
		},
	}
	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Command: []string{"echo custom-override"},
			Hosts: []v2.Host{
				{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
			},
		},
	}
	cluster.Name = "mixed-cmd-override"

	mounts := []v2.MountImage{
		{
			Name:      "rootfs-amd64",
			Type:      v2.RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "amd64",
			Cmd:       []string{"echo default-amd64"},
		},
		{
			Name:      "rootfs-arm64",
			Type:      v2.RootfsImage,
			ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
			Arch:      "arm64",
			Cmd:       []string{"echo default-arm64"},
		},
	}

	mgr := &Default{
		execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
			return ex, nil
		},
	}
	if err := mgr.Apply(cluster, mounts, []string{"10.0.0.1:22", "10.0.0.2:22"}); err != nil {
		t.Fatalf("Guest.Apply failed: %v", err)
	}
	for _, host := range []string{"10.0.0.1:22", "10.0.0.2:22"} {
		cmds := ex.executed[host]
		if len(cmds) != 1 || !strings.Contains(cmds[0], "custom-override") {
			t.Fatalf("host %s did not receive custom override command once: %v", host, cmds)
		}
	}
}

func TestGuestApplyDeduplicatesMultiArchAppImageOnMaster0(t *testing.T) {
	for _, tc := range []struct {
		name         string
		master0Uname string
		wantCtrName  string
		wantCmd      string
	}{
		{
			name:         "amd64_master0_runs_amd64_app_once",
			master0Uname: "x86_64",
			wantCtrName:  "calico-amd64",
			wantCmd:      "helm upgrade --install calico-amd64",
		},
		{
			name:         "arm64_master0_runs_arm64_app_once",
			master0Uname: "aarch64",
			wantCtrName:  "calico-arm64",
			wantCmd:      "helm upgrade --install calico-arm64",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := &mockGuestExecer{
				archByHost: map[string]string{
					"10.0.0.1:22": tc.master0Uname,
				},
			}
			cluster := &v2.Cluster{
				Spec: v2.ClusterSpec{
					Hosts: []v2.Host{
						{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
						{IPS: []string{"10.0.0.2:22"}, Roles: []string{v2.NODE}},
					},
				},
			}
			cluster.Name = "app-guest-dedup"

			mounts := []v2.MountImage{
				{
					Name:      "calico-amd64",
					Type:      v2.AppImage,
					ImageName: "uhub.service.ucloud.cn/umirror/calico:v3.27.4",
					Arch:      "amd64",
					Cmd:       []string{"helm upgrade --install calico-amd64"},
				},
				{
					Name:      "calico-arm64",
					Type:      v2.AppImage,
					ImageName: "uhub.service.ucloud.cn/umirror/calico:v3.27.4",
					Arch:      "arm64",
					Cmd:       []string{"helm upgrade --install calico-arm64"},
				},
			}

			mgr := &Default{
				execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
					return ex, nil
				},
			}

			if err := mgr.Apply(cluster, mounts, []string{"10.0.0.1:22", "10.0.0.2:22"}); err != nil {
				t.Fatalf("Guest.Apply failed: %v", err)
			}

			masterCmds := ex.executed["10.0.0.1:22"]
			if len(masterCmds) != 1 {
				t.Fatalf("expected calico CMD executed ONCE on master0, got %d: %v", len(masterCmds), masterCmds)
			}
			if !strings.Contains(masterCmds[0], tc.wantCtrName) || !strings.Contains(masterCmds[0], tc.wantCmd) {
				t.Fatalf("master0 executed wrong mount: got %q, want ctr %q and cmd %q", masterCmds[0], tc.wantCtrName, tc.wantCmd)
			}
			if len(ex.executed["10.0.0.2:22"]) != 0 {
				t.Fatalf("worker node should not execute AppImage commands, got %v", ex.executed["10.0.0.2:22"])
			}
		})
	}

	t.Run("arm64_master0_honors_custom_cmd_override_once", func(t *testing.T) {
		ex := &mockGuestExecer{
			archByHost: map[string]string{
				"10.0.0.1:22": "aarch64",
			},
		}
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Command: []string{"kubectl apply -f custom-calico.yaml"},
				Hosts: []v2.Host{
					{IPS: []string{"10.0.0.1:22"}, Roles: []string{v2.MASTER}},
				},
			},
		}
		cluster.Name = "app-guest-cmd-override"

		mounts := []v2.MountImage{
			{
				Name:      "calico-amd64",
				Type:      v2.AppImage,
				ImageName: "uhub.service.ucloud.cn/umirror/calico:v3.27.4",
				Arch:      "amd64",
				Cmd:       []string{"helm upgrade --install calico-amd64"},
			},
			{
				Name:      "calico-arm64",
				Type:      v2.AppImage,
				ImageName: "uhub.service.ucloud.cn/umirror/calico:v3.27.4",
				Arch:      "arm64",
				Cmd:       []string{"helm upgrade --install calico-arm64"},
			},
		}

		mgr := &Default{
			execerFactory: func(_ *v2.Cluster) (exec.Interface, error) {
				return ex, nil
			},
		}
		if err := mgr.Apply(cluster, mounts, []string{"10.0.0.1:22"}); err != nil {
			t.Fatalf("Guest.Apply failed: %v", err)
		}
		cmds := ex.executed["10.0.0.1:22"]
		if len(cmds) != 1 || !strings.Contains(cmds[0], "calico-arm64") || !strings.Contains(cmds[0], "custom-calico.yaml") {
			t.Fatalf("expected custom override executed once via calico-arm64, got %v", cmds)
		}
	})
}
