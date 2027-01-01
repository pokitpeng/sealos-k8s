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

package checker

import (
	"context"
	"strings"
	"testing"

	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

type fakeCheckerExec struct {
	cmdHandler func(host, cmd string) ([]byte, error)
}

func (f *fakeCheckerExec) Copy(host, src, dst string) error               { return nil }
func (f *fakeCheckerExec) Fetch(host, src, dst string) error              { return nil }
func (f *fakeCheckerExec) CmdAsync(host string, cmds ...string) error     { return nil }
func (f *fakeCheckerExec) CmdAsyncWithContext(ctx context.Context, host string, cmds ...string) error {
	return nil
}
func (f *fakeCheckerExec) CmdToString(host, cmd, spilt string) (string, error) { return "", nil }
func (f *fakeCheckerExec) Ping(host string) error                              { return nil }
func (f *fakeCheckerExec) Cmd(host, cmd string) ([]byte, error) {
	return f.cmdHandler(host, cmd)
}

func newTestCluster(masters, nodes []string) *v2.Cluster {
	hosts := []v2.Host{
		{Roles: []string{v2.MASTER}, IPS: masters},
	}
	if len(nodes) > 0 {
		hosts = append(hosts, v2.Host{Roles: []string{v2.NODE}, IPS: nodes})
	}
	return &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: hosts,
		},
	}
}

func TestContainerdCheckerAllowsHostDockerAndSystemContainerd(t *testing.T) {
	cluster := newTestCluster([]string{"192.168.1.10:22"}, []string{"192.168.1.11:22"})
	fakeExec := &fakeCheckerExec{
		cmdHandler: func(host, cmd string) ([]byte, error) {
			switch {
			case strings.Contains(cmd, "sealos-containerd.service"):
				// Host may have dockerd / containerd.service / docker.sock,
				// but no sealos-containerd or kubelet residue -> empty output.
				return []byte(""), nil
			case strings.Contains(cmd, "ss -Htanl"):
				return []byte(`LISTEN 0 128 0.0.0.0:22 0.0.0.0:*
LISTEN 0 4096 0.0.0.0:80 0.0.0.0:*
LISTEN 0 4096 127.0.0.1:2375 0.0.0.0:*
`), nil
			case strings.Contains(cmd, "ip -o -4 route"):
				return []byte(`default via 192.168.1.1 dev eth0 proto static
192.168.1.0/24 dev eth0 proto kernel scope link src 192.168.1.10
172.17.0.0/16 dev docker0 proto kernel scope link src 172.17.0.1
2: eth0    inet 192.168.1.10/24 brd 192.168.1.255 scope global eth0
3: docker0 inet 172.17.0.1/16 brd 172.17.255.255 scope global docker0
`), nil
			default:
				t.Fatalf("unexpected command: %s", cmd)
				return nil, nil
			}
		},
	}

	c := &ContainerdChecker{
		IPs:    []string{"192.168.1.10:22", "192.168.1.11:22"},
		execer: fakeExec,
	}
	if err := c.Check(cluster, PhasePre); err != nil {
		t.Fatalf("expected host with Docker/system containerd to pass preflight, got error: %v", err)
	}
}

func TestContainerdCheckerBlocksIsolatedOrK8sResidue(t *testing.T) {
	cases := []struct {
		name    string
		finding string
	}{
		{name: "sealos-containerd active", finding: "SERVICE_ACTIVE:sealos-containerd.service"},
		{name: "sealos-containerd unit exists", finding: "UNIT_EXISTS:/etc/systemd/system/sealos-containerd.service"},
		{name: "isolated socket exists", finding: "SOCKET_EXISTS:/run/sealos-containerd/containerd.sock"},
		{name: "kubelet active", finding: "SERVICE_ACTIVE:kubelet.service"},
		{name: "admin.conf exists", finding: "FILE_EXISTS:/etc/kubernetes/admin.conf"},
		{name: "kubelet.conf exists", finding: "FILE_EXISTS:/etc/kubernetes/kubelet.conf"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newTestCluster([]string{"192.168.1.10:22"}, nil)
			fakeExec := &fakeCheckerExec{
				cmdHandler: func(host, cmd string) ([]byte, error) {
					if strings.Contains(cmd, "sealos-containerd.service") {
						return []byte(tc.finding + "\n"), nil
					}
					return []byte(""), nil
				},
			}
			c := &ContainerdChecker{
				IPs:    []string{"192.168.1.10:22"},
				execer: fakeExec,
			}
			err := c.Check(cluster, PhasePre)
			if err == nil {
				t.Fatalf("expected residue error for %s, got nil", tc.finding)
			}
			if !strings.Contains(err.Error(), tc.finding) {
				t.Fatalf("error = %v, want finding %q", err, tc.finding)
			}
		})
	}
}

func TestContainerdCheckerPortConflictsRoleAware(t *testing.T) {
	cluster := newTestCluster([]string{"192.168.1.10:22"}, []string{"192.168.1.11:22"})

	t.Run("master blocked when 6443 occupied", func(t *testing.T) {
		fakeExec := &fakeCheckerExec{
			cmdHandler: func(host, cmd string) ([]byte, error) {
				if strings.Contains(cmd, "ss -Htanl") && host == "192.168.1.10:22" {
					return []byte("LISTEN 0 4096 [::]:6443 [::]:*\n"), nil
				}
				return []byte(""), nil
			},
		}
		c := &ContainerdChecker{IPs: []string{"192.168.1.10:22"}, execer: fakeExec}
		err := c.Check(cluster, PhasePre)
		if err == nil || !strings.Contains(err.Error(), "6443") {
			t.Fatalf("expected port 6443 conflict error, got %v", err)
		}
	})

	t.Run("worker not blocked when port 5000 occupied (master0 is registry)", func(t *testing.T) {
		fakeExec := &fakeCheckerExec{
			cmdHandler: func(host, cmd string) ([]byte, error) {
				if strings.Contains(cmd, "ss -Htanl") && host == "192.168.1.11:22" {
					return []byte("LISTEN 0 4096 0.0.0.0:5000 0.0.0.0:*\n"), nil
				}
				return []byte(""), nil
			},
		}
		c := &ContainerdChecker{IPs: []string{"192.168.1.11:22"}, execer: fakeExec}
		if err := c.Check(cluster, PhasePre); err != nil {
			t.Fatalf("worker node should not be blocked by port 5000, got %v", err)
		}
	})

	t.Run("registry node blocked when registryPort occupied with override hint", func(t *testing.T) {
		fakeExec := &fakeCheckerExec{
			cmdHandler: func(host, cmd string) ([]byte, error) {
				if strings.Contains(cmd, "ss -Htanl") && host == "192.168.1.10:22" {
					return []byte("docker-pr 1234 root 4u IPv4 12345 0t0 TCP *:5000 (LISTEN)\n"), nil
				}
				return []byte(""), nil
			},
		}
		c := &ContainerdChecker{IPs: []string{"192.168.1.10:22"}, execer: fakeExec}
		err := c.Check(cluster, PhasePre)
		if err == nil || !strings.Contains(err.Error(), "--env registryPort=") {
			t.Fatalf("expected registryPort conflict with --env registryPort hint, got %v", err)
		}

		// Changing registryPort to 5001 avoids the conflict.
		cCustom := &ContainerdChecker{
			IPs:     []string{"192.168.1.10:22"},
			Options: ContainerdCheckerOptions{RegistryPort: "5001"},
			execer:  fakeExec,
		}
		if err := cCustom.Check(cluster, PhasePre); err != nil {
			t.Fatalf("expected custom registryPort=5001 to pass, got %v", err)
		}
	})

	t.Run("any node blocked when kubelet healthz port 10248 occupied", func(t *testing.T) {
		fakeExec := &fakeCheckerExec{
			cmdHandler: func(host, cmd string) ([]byte, error) {
				if strings.Contains(cmd, "ss -Htanl") {
					return []byte("LISTEN 0 128 127.0.0.1:10248 0.0.0.0:*\n"), nil
				}
				return []byte(""), nil
			},
		}
		c := &ContainerdChecker{IPs: []string{"192.168.1.11:22"}, execer: fakeExec}
		err := c.Check(cluster, PhasePre)
		if err == nil || !strings.Contains(err.Error(), "10248") {
			t.Fatalf("expected port 10248 conflict error, got %v", err)
		}
	})
}

func TestContainerdCheckerCIDROverlap(t *testing.T) {
	cluster := newTestCluster([]string{"192.168.1.10:22"}, nil)

	tests := []struct {
		name          string
		podSubnet     string
		serviceSubnet string
		ipOutput      string
		wantErrSubstr string
	}{
		{
			name:          "default subnets pass with standard eth0 and docker0",
			podSubnet:     DefaultPodSubnet,
			serviceSubnet: DefaultServiceSubnet,
			ipOutput: `default via 192.168.1.1 dev eth0
192.168.1.0/24 dev eth0 proto kernel scope link src 192.168.1.10
172.17.0.0/16 dev docker0 proto kernel scope link src 172.17.0.1
default via fe80::1 dev eth0
2: eth0 inet 192.168.1.10/24 scope global eth0
3: docker0 inet 172.17.0.1/16 scope global docker0
`,
		},
		{
			name:          "podSubnet overlaps docker bridge subnet",
			podSubnet:     "100.64.0.0/10",
			serviceSubnet: "10.96.0.0/22",
			ipOutput: `default via 192.168.1.1 dev eth0
3: docker0 inet 100.64.10.1/16 scope global docker0
`,
			wantErrSubstr: "podSubnet (100.64.0.0/10) overlaps with host network 100.64.0.0/16 (interface docker0)",
		},
		{
			name:          "serviceSubnet overlaps host interface subnet",
			podSubnet:     "100.64.0.0/10",
			serviceSubnet: "10.96.0.0/22",
			ipOutput: `2: eth0 inet 10.96.1.50/24 scope global eth0
`,
			wantErrSubstr: "serviceSubnet (10.96.0.0/22) overlaps with host network 10.96.1.0/24 (interface eth0)",
		},
		{
			name:          "custom podSubnet overlaps docker custom route",
			podSubnet:     "172.20.1.0/24",
			serviceSubnet: "10.96.0.0/22",
			ipOutput: `172.20.0.0/16 dev br-abcdef proto kernel scope link src 172.20.0.1
`,
			wantErrSubstr: "podSubnet (172.20.1.0/24) overlaps with host network 172.20.0.0/16 (route dev br-abcdef)",
		},
		{
			name:          "dual-stack IPv6 overlap detected",
			podSubnet:     "100.64.0.0/10,fd00:10:244::/56",
			serviceSubnet: "10.96.0.0/22",
			ipOutput: `2: eth0 inet6 fd00:10:244:1::1/64 scope global
`,
			wantErrSubstr: "podSubnet (fd00:10:244::/56) overlaps with host network fd00:10:244:1::/64 (interface eth0)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeExec := &fakeCheckerExec{
				cmdHandler: func(host, cmd string) ([]byte, error) {
					if strings.Contains(cmd, "ip -o -4 route") {
						return []byte(tc.ipOutput), nil
					}
					return []byte(""), nil
				},
			}
			c := &ContainerdChecker{
				IPs: []string{"192.168.1.10:22"},
				Options: ContainerdCheckerOptions{
					PodSubnet:     tc.podSubnet,
					ServiceSubnet: tc.serviceSubnet,
				},
				execer: fakeExec,
			}
			err := c.Check(cluster, PhasePre)
			if tc.wantErrSubstr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected CIDR overlap error containing %q, got nil", tc.wantErrSubstr)
			}
			if !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErrSubstr)
			}
		})
	}
}
