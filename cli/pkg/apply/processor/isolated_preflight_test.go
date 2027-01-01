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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/kubernetes/cmd/kubeadm/app/apis/kubeadm"

	"github.com/labring/sealos/pkg/clusterfile"
	pkgRuntime "github.com/labring/sealos/pkg/runtime"
	kubetypes "github.com/labring/sealos/pkg/runtime/kubernetes/types"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

type stubRuntimeConfigClusterFile struct {
	runtimeCfg pkgRuntime.Config
	processErr error
	calls      int
}

func (s *stubRuntimeConfigClusterFile) Process() error {
	s.calls++
	return s.processErr
}
func (s *stubRuntimeConfigClusterFile) GetCluster() *v2.Cluster       { return nil }
func (s *stubRuntimeConfigClusterFile) GetConfigs() []v2.Config       { return nil }
func (s *stubRuntimeConfigClusterFile) GetRuntimeConfig() pkgRuntime.Config { return s.runtimeCfg }

func TestBuildContainerdCheckerOptionsPrecedenceAndEmptyMounts(t *testing.T) {
	rtCfg := &kubetypes.KubeadmConfig{
		ClusterConfiguration: kubeadm.ClusterConfiguration{
			Networking: kubeadm.Networking{
				PodSubnet:     "10.244.0.0/16",
				ServiceSubnet: "10.98.0.0/16",
			},
		},
	}
	cf := &stubRuntimeConfigClusterFile{runtimeCfg: rtCfg}

	t.Run("CreateProcessor.Check with empty Mounts honors extraEnvs over Spec.Env", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Hosts: []v2.Host{
					{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}},
					{Roles: []string{v2.NODE}, IPS: []string{"192.168.1.11:22"}},
				},
				Env: []string{
					v2.ImageCRIEndpointSysKey + "=unix:///run/spec-containerd/containerd.sock",
					"registryPort=5001",
				},
			},
			// Status.Mounts intentionally empty (CreateProcessor.Check runs before PreProcess)
		}
		extraEnvs := map[string]string{
			v2.ImageCRIEndpointSysKey: "unix:///run/extra-containerd/containerd.sock",
			"registryPort":            "5002",
		}

		opts := buildContainerdCheckerOptions(cluster, cf, extraEnvs, nil)
		if opts.CRIEndpoint != "/run/extra-containerd/containerd.sock" {
			t.Fatalf("CRIEndpoint = %q, want /run/extra-containerd/containerd.sock", opts.CRIEndpoint)
		}
		if opts.RegistryPort != "5002" {
			t.Fatalf("RegistryPort = %q, want 5002", opts.RegistryPort)
		}
		if opts.PodSubnet != "10.244.0.0/16" || opts.ServiceSubnet != "10.98.0.0/16" {
			t.Fatalf("subnets = (%q, %q), want (10.244.0.0/16, 10.98.0.0/16)", opts.PodSubnet, opts.ServiceSubnet)
		}
	})

	t.Run("Spec.Env overrides mounted rootfs when extraEnvs omitted", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Hosts: []v2.Host{
					{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}},
				},
				Env: []string{
					v2.ImageCRIEndpointSysKey + "=unix:///run/spec-containerd/containerd.sock",
					"registryPort=5003",
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Type: v2.RootfsImage,
						Env: map[string]string{
							v2.ImageCRIEndpointSysKey: "/run/rootfs-containerd/containerd.sock",
							"registryPort":            "5000",
						},
					},
				},
			},
		}

		opts := buildContainerdCheckerOptions(cluster, cf, nil, nil)
		if opts.CRIEndpoint != "/run/spec-containerd/containerd.sock" {
			t.Fatalf("CRIEndpoint = %q, want /run/spec-containerd/containerd.sock", opts.CRIEndpoint)
		}
		if opts.RegistryPort != "5003" {
			t.Fatalf("RegistryPort = %q, want 5003", opts.RegistryPort)
		}
	})

	t.Run("mounted rootfs env used when extraEnvs and Spec.Env unset", func(t *testing.T) {
		cluster := &v2.Cluster{
			Spec: v2.ClusterSpec{
				Hosts: []v2.Host{
					{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}},
				},
			},
			Status: v2.ClusterStatus{
				Mounts: []v2.MountImage{
					{
						Type: v2.RootfsImage,
						Env: map[string]string{
							v2.ImageCRIEndpointSysKey: "unix:///run/rootfs-containerd/containerd.sock",
							"registryPort":            "5004",
						},
					},
				},
			},
		}

		opts := buildContainerdCheckerOptions(cluster, cf, nil, []string{"192.168.1.12:22"})
		if opts.CRIEndpoint != "/run/rootfs-containerd/containerd.sock" {
			t.Fatalf("CRIEndpoint = %q, want /run/rootfs-containerd/containerd.sock", opts.CRIEndpoint)
		}
		if opts.RegistryPort != "5004" {
			t.Fatalf("RegistryPort = %q, want 5004", opts.RegistryPort)
		}
		if len(opts.MasterIPs) != 2 {
			t.Fatalf("MasterIPs = %v, want 2 entries including extraMasters", opts.MasterIPs)
		}
	})
}

func TestScaleProcessorJoinCheckPropagatesClusterFileError(t *testing.T) {
	badFile := filepath.Join(t.TempDir(), "Clusterfile")
	// Invalid Go template syntax forces ClusterFile.Process() to fail.
	if err := os.WriteFile(badFile, []byte("apiVersion: apps.sealos.io/v1beta1\nkind: Cluster\nmetadata:\n  name: {{ .Values.unterminated\n"), 0o600); err != nil {
		t.Fatalf("write bad Clusterfile: %v", err)
	}

	cf := clusterfile.NewClusterFile(badFile)
	proc := &ScaleProcessor{
		ClusterFile: cf,
		NodesToJoin: []string{"192.168.1.11:22"},
		IsScaleUp:   true,
	}
	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{
				{Roles: []string{v2.MASTER}, IPS: []string{"192.168.1.10:22"}},
			},
		},
	}

	err := proc.JoinCheck(cluster)
	if err == nil {
		t.Fatal("expected ScaleProcessor.JoinCheck to propagate ClusterFile.Process() error, got nil")
	}
	var checkErr *CheckError
	if !errors.As(err, &checkErr) {
		t.Fatalf("expected *CheckError wrapper, got %T: %v", err, err)
	}

	// Verify repeated Process() (e.g., if PreProcess were called) replays the same error instead of returning nil.
	if replayErr := cf.Process(); replayErr == nil {
		t.Fatal("expected second ClusterFile.Process() call to replay initial error, got nil")
	}
}
