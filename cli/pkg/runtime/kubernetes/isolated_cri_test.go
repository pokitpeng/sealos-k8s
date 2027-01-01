/*
Copyright 2026 sealos-k8s contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package kubernetes

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/runtime/kubernetes/types"
	"github.com/labring/sealos/pkg/ssh"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

type recordingSSH struct {
	mu          sync.Mutex
	cmdToStrLog []string
	responses   map[string]string
}

var _ ssh.Interface = (*recordingSSH)(nil)

func (r *recordingSSH) Copy(host, src, dst string) error               { return nil }
func (r *recordingSSH) Fetch(host, src, dst string) error              { return nil }
func (r *recordingSSH) CmdAsync(host string, cmds ...string) error     { return nil }
func (r *recordingSSH) CmdAsyncWithContext(ctx context.Context, host string, cmds ...string) error {
	return nil
}
func (r *recordingSSH) Cmd(host, cmd string) ([]byte, error) { return nil, nil }
func (r *recordingSSH) Ping(host string) error               { return nil }

func (r *recordingSSH) CmdToString(host, cmd, spilt string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmdToStrLog = append(r.cmdToStrLog, host+"|"+cmd)
	if resp, ok := r.responses[cmd]; ok {
		return resp, nil
	}
	return "", nil
}

func newIsolatedCluster() *v2.Cluster {
	return &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{
				{
					Roles: []string{v2.MASTER},
					IPS:   []string{"192.168.1.10:22"},
				},
			},
		},
		Status: v2.ClusterStatus{
			Mounts: []v2.MountImage{
				{
					Type:      v2.RootfsImage,
					ImageName: "ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8",
					Env: map[string]string{
						v2.ImageCRIEndpointSysKey:   "/run/sealos-containerd/containerd.sock",
						v2.ImageCRIConfigSysKey:     "/etc/sealos-containerd/config.toml",
						v2.ImageCRIBinDirSysKey:     "/opt/sealos-cri/bin",
						v2.ImageImageEndpointSysKey: "/var/run/image-cri-shim.sock",
					},
				},
			},
		},
	}
}

func TestSetCGroupDriverAndSocketUsesConfiguredIsolatedCRI(t *testing.T) {
	cluster := newIsolatedCluster()
	cluster.Name = "default"
	pr := constants.NewPathResolver(cluster.Name)
	expectedCGroupCmd := pr.RootFSSealctlPath() + " cri cgroup-driver --short --socket-path '/run/sealos-containerd/containerd.sock' --config '/etc/sealos-containerd/config.toml'"

	rec := &recordingSSH{
		responses: map[string]string{
			expectedCGroupCmd: "systemd",
		},
	}
	rt := &KubeadmRuntime{
		cluster:       cluster,
		kubeadmConfig: types.NewKubeadmConfig(),
		execer:        rec,
		pathResolver:  pr,
		remoteUtil:    ssh.NewRemoteFromSSH(cluster.Name, rec),
	}

	if err := rt.setCGroupDriverAndSocket("192.168.1.10:22"); err != nil {
		t.Fatalf("setCGroupDriverAndSocket() error = %v", err)
	}

	// Must NOT call `sealctl cri socket` when SEALOS_SYS_CRI_ENDPOINT is configured.
	if len(rec.cmdToStrLog) != 1 {
		t.Fatalf("expected exactly 1 remote command (cgroup-driver only), got %d: %v", len(rec.cmdToStrLog), rec.cmdToStrLog)
	}
	wantCall := "192.168.1.10:22|" + expectedCGroupCmd
	if rec.cmdToStrLog[0] != wantCall {
		t.Fatalf("remote command = %q, want %q", rec.cmdToStrLog[0], wantCall)
	}

	const wantSocket = "unix:///run/sealos-containerd/containerd.sock"
	if got := rt.kubeadmConfig.InitConfiguration.NodeRegistration.CRISocket; got != wantSocket {
		t.Fatalf("InitConfiguration.CRISocket = %q, want %q", got, wantSocket)
	}
	if got := rt.kubeadmConfig.JoinConfiguration.NodeRegistration.CRISocket; got != wantSocket {
		t.Fatalf("JoinConfiguration.CRISocket = %q, want %q", got, wantSocket)
	}
	if got := rt.kubeadmConfig.KubeletConfiguration.ContainerRuntimeEndpoint; got != wantSocket {
		t.Fatalf("KubeletConfiguration.ContainerRuntimeEndpoint = %q, want %q", got, wantSocket)
	}
	if got := rt.kubeadmConfig.KubeletConfiguration.CgroupDriver; got != "systemd" {
		t.Fatalf("KubeletConfiguration.CgroupDriver = %q, want systemd", got)
	}
}

func TestSetCGroupDriverAndSocketFallsBackToDetectWhenUnset(t *testing.T) {
	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{
				{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}},
			},
		},
	}
	cluster.Name = "default"
	pr := constants.NewPathResolver(cluster.Name)
	socketCmd := pr.RootFSSealctlPath() + " cri socket"
	cgroupCmd := pr.RootFSSealctlPath() + " cri cgroup-driver --short --socket-path '/run/containerd/containerd.sock'"

	rec := &recordingSSH{
		responses: map[string]string{
			socketCmd: "/run/containerd/containerd.sock",
			cgroupCmd: "systemd",
		},
	}
	rt := &KubeadmRuntime{
		cluster:       cluster,
		kubeadmConfig: types.NewKubeadmConfig(),
		execer:        rec,
		pathResolver:  pr,
		remoteUtil:    ssh.NewRemoteFromSSH(cluster.Name, rec),
	}

	if err := rt.setCGroupDriverAndSocket("192.168.1.10:22"); err != nil {
		t.Fatalf("setCGroupDriverAndSocket() error = %v", err)
	}
	if len(rec.cmdToStrLog) != 2 {
		t.Fatalf("expected 2 remote commands (socket + cgroup-driver), got %v", rec.cmdToStrLog)
	}
	if got := rt.kubeadmConfig.KubeletConfiguration.ContainerRuntimeEndpoint; got != "unix:///run/containerd/containerd.sock" {
		t.Fatalf("ContainerRuntimeEndpoint = %q, want unix:///run/containerd/containerd.sock", got)
	}
}

func TestIsolatedCrictlAndKubeadmCommands(t *testing.T) {
	cluster := newIsolatedCluster()
	cluster.Name = "default"
	rt := &KubeadmRuntime{
		cluster:       cluster,
		kubeadmConfig: types.NewKubeadmConfig(),
		pathResolver:  constants.NewPathResolver(cluster.Name),
	}

	if got := rt.crictlCommandPrefix(true); got != "'/opt/sealos-cri/bin/crictl' --runtime-endpoint 'unix:///run/sealos-containerd/containerd.sock' --image-endpoint 'unix:///var/run/image-cri-shim.sock'" {
		t.Fatalf("crictlCommandPrefix(true) = %q", got)
	}
	if got := rt.crictlCommandPrefix(false); got != "'/opt/sealos-cri/bin/crictl' --runtime-endpoint 'unix:///run/sealos-containerd/containerd.sock'" {
		t.Fatalf("crictlCommandPrefix(false) = %q", got)
	}

	initCmd := rt.Command(InitMaster)
	if !strings.HasPrefix(initCmd, "PATH='/opt/sealos-cri/bin':$PATH kubeadm init ") {
		t.Fatalf("Command(InitMaster) = %q, want isolated PATH prefix", initCmd)
	}

	resetCmd := rt.buildResetNodeCommand()
	if !strings.Contains(resetCmd, "PATH='/opt/sealos-cri/bin':$PATH kubeadm reset -f") {
		t.Fatalf("buildResetNodeCommand() = %q, want isolated PATH prefix", resetCmd)
	}
	if !strings.Contains(resetCmd, "--cri-socket 'unix:///run/sealos-containerd/containerd.sock'") {
		t.Fatalf("buildResetNodeCommand() = %q, want isolated --cri-socket flag", resetCmd)
	}
	if strings.Contains(resetCmd, "rm -rf /etc/cni") {
		t.Fatalf("buildResetNodeCommand() = %q, must not delete /etc/cni directory itself", resetCmd)
	}
	const wantCNIClean = "(if [ -d /etc/cni/net.d ]; then find /etc/cni/net.d -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +; fi)"
	if !strings.Contains(resetCmd, wantCNIClean) {
		t.Fatalf("buildResetNodeCommand() = %q, want safe /etc/cni/net.d content cleanup %q", resetCmd, wantCNIClean)
	}
}

func TestBuildResetNodeCommandPreservesCNIDir(t *testing.T) {
	const wantCNIClean = "(if [ -d /etc/cni/net.d ]; then find /etc/cni/net.d -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +; fi)"

	cases := []struct {
		name    string
		cluster *v2.Cluster
	}{
		{
			name:    "isolated CRI cluster",
			cluster: newIsolatedCluster(),
		},
		{
			name: "default cluster without isolated CRI env",
			cluster: &v2.Cluster{
				Spec: v2.ClusterSpec{
					Hosts: []v2.Host{{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.cluster.Name = "default"
			rt := &KubeadmRuntime{
				cluster:       tc.cluster,
				kubeadmConfig: types.NewKubeadmConfig(),
				pathResolver:  constants.NewPathResolver(tc.cluster.Name),
			}
			resetCmd := rt.buildResetNodeCommand()
			if strings.Contains(resetCmd, "rm -rf /etc/cni") {
				t.Fatalf("buildResetNodeCommand() = %q, must never remove /etc/cni or /etc/cni/net.d directory itself", resetCmd)
			}
			if !strings.Contains(resetCmd, wantCNIClean) {
				t.Fatalf("buildResetNodeCommand() = %q, want in-place /etc/cni/net.d content cleanup %q", resetCmd, wantCNIClean)
			}
		})
	}
}

func TestBuildResetNodeCommandEmptyAndSpecialPaths(t *testing.T) {
	t.Run("empty CRIEndpoint and CRIBinDir omits --cri-socket and PATH prefix", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Hosts: []v2.Host{{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}}},
			},
		}
		cluster.Name = "default"
		rt := &KubeadmRuntime{
			cluster:       cluster,
			kubeadmConfig: types.NewKubeadmConfig(),
			pathResolver:  constants.NewPathResolver(cluster.Name),
		}

		resetCmd := rt.buildResetNodeCommand()
		if strings.Contains(resetCmd, "--cri-socket") {
			t.Fatalf("buildResetNodeCommand() = %q, must not include --cri-socket when CRIEndpoint is empty", resetCmd)
		}
		if strings.Contains(resetCmd, "PATH=") {
			t.Fatalf("buildResetNodeCommand() = %q, must not include PATH= when CRIBinDir is empty", resetCmd)
		}
		if !strings.Contains(resetCmd, "if which kubeadm;then kubeadm reset -f") {
			t.Fatalf("buildResetNodeCommand() = %q, want plain kubeadm reset", resetCmd)
		}
	})

	t.Run("paths with spaces and single quotes are shell-escaped", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Hosts: []v2.Host{{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}}},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Type: v2.RootfsImage,
						Env: map[string]string{
							v2.ImageCRIEndpointSysKey:   "/run/sealos cri's/containerd.sock",
							v2.ImageCRIBinDirSysKey:     "/opt/sealos cri's/bin",
							v2.ImageImageEndpointSysKey: "/var/run/shim dir/image-cri-shim.sock",
						},
					},
				},
			},
		}
		cluster.Name = "default"
		rt := &KubeadmRuntime{
			cluster:       cluster,
			kubeadmConfig: types.NewKubeadmConfig(),
			pathResolver:  constants.NewPathResolver(cluster.Name),
		}

		wantBin := shellArgument("/opt/sealos cri's/bin/crictl")
		wantCRI := shellArgument("unix:///run/sealos cri's/containerd.sock")
		wantImg := shellArgument("unix:///var/run/shim dir/image-cri-shim.sock")

		gotPrefix := rt.crictlCommandPrefix(true)
		wantPrefix := wantBin + " --runtime-endpoint " + wantCRI + " --image-endpoint " + wantImg
		if gotPrefix != wantPrefix {
			t.Fatalf("crictlCommandPrefix(true) = %q, want %q", gotPrefix, wantPrefix)
		}

		resetCmd := rt.buildResetNodeCommand()
		wantPathPrefix := "PATH=" + shellArgument("/opt/sealos cri's/bin") + ":$PATH kubeadm reset -f"
		if !strings.Contains(resetCmd, wantPathPrefix) {
			t.Fatalf("buildResetNodeCommand() = %q, want escaped PATH prefix %q", resetCmd, wantPathPrefix)
		}
		if !strings.Contains(resetCmd, "--cri-socket "+wantCRI) {
			t.Fatalf("buildResetNodeCommand() = %q, want escaped --cri-socket %q", resetCmd, wantCRI)
		}
	})
}

func TestUpgradeCommandsUseWithCRIBinPath(t *testing.T) {
	cluster := newIsolatedCluster()
	cluster.Name = "default"
	rt := &KubeadmRuntime{
		cluster:       cluster,
		kubeadmConfig: types.NewKubeadmConfig(),
		pathResolver:  constants.NewPathResolver(cluster.Name),
	}

	applyCmd, err := getUpgradeApplyCmd("v1.36.8")
	if err != nil {
		t.Fatalf("getUpgradeApplyCmd() error = %v", err)
	}
	if got := rt.withCRIBinPath(applyCmd); !strings.HasPrefix(got, "PATH='/opt/sealos-cri/bin':$PATH kubeadm upgrade apply ") {
		t.Fatalf("withCRIBinPath(applyCmd) = %q", got)
	}

	nodeCmd, err := getUpgradeNodeCmd("v1.36.8")
	if err != nil {
		t.Fatalf("getUpgradeNodeCmd() error = %v", err)
	}
	if got := rt.withCRIBinPath(nodeCmd); !strings.HasPrefix(got, "PATH='/opt/sealos-cri/bin':$PATH kubeadm upgrade node ") {
		t.Fatalf("withCRIBinPath(nodeCmd) = %q", got)
	}

	certCmd := buildRegenerateRemoteCertCmd(apiserverKubeletClientCertName, "/tmp/kubeadm-migration.yaml", []string{"apiserver-kubelet-client.crt"})
	if got := rt.withCRIBinPath(certCmd); !strings.HasPrefix(got, "PATH='/opt/sealos-cri/bin':$PATH bash -c '") {
		t.Fatalf("withCRIBinPath(certCmd) = %q", got)
	}

	adminCmd := buildRegenerateRemoteAdminKubeConfigCmd("/tmp/kubeadm-migration.yaml")
	if got := rt.withCRIBinPath(adminCmd); !strings.HasPrefix(got, "PATH='/opt/sealos-cri/bin':$PATH bash -c '") {
		t.Fatalf("withCRIBinPath(adminCmd) = %q", got)
	}
}
