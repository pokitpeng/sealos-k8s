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

package kubernetes

import (
	"reflect"
	"strings"
	"testing"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/runtime/decode"
	"github.com/labring/sealos/pkg/runtime/kubernetes/types"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

func newTopologyTestRuntime(t *testing.T, kubeVersion string, userConfig *types.KubeadmConfig) *KubeadmRuntime {
	t.Helper()
	cluster := &v2.Cluster{
		Spec: v2.ClusterSpec{
			Hosts: []v2.Host{
				{
					IPS:   []string{"192.168.0.2"},
					Roles: []string{v2.MASTER},
				},
			},
		},
		Status: v2.ClusterStatus{
			Mounts: []v2.MountImage{
				{
					Type: v2.RootfsImage,
					Labels: map[string]string{
						v2.ImageKubeVersionKey: kubeVersion,
						v2.ImageVIPKey:         "10.103.97.2",
					},
				},
			},
		},
	}
	cluster.Name = "test-cluster"

	if userConfig == nil {
		userConfig = types.NewKubeadmConfig()
	}

	return &KubeadmRuntime{
		cluster: cluster,
		config: &types.Config{
			KubeadmConfig:   userConfig,
			APIServerDomain: constants.DefaultAPIServerDomain,
		},
		kubeadmConfig: types.NewKubeadmConfig(),
		pathResolver:  tokenTestPaths{dir: t.TempDir()},
	}
}

func TestGetRawConfigTopologyManagerByKubernetesVersion(t *testing.T) {
	tests := []struct {
		name                 string
		version              string
		wantKeepPreferOption bool
	}{
		{
			name:                 "v1.36.8 retains prefer-closest-numa-nodes",
			version:              "v1.36.8",
			wantKeepPreferOption: true,
		},
		{
			name:                 "v1.34.13 retains prefer-closest-numa-nodes",
			version:              "v1.34.13",
			wantKeepPreferOption: true,
		},
		{
			name:                 "v1.28.0 retains prefer-closest-numa-nodes",
			version:              "v1.28.0",
			wantKeepPreferOption: true,
		},
		{
			name:                 "v1.27.16 strips prefer-closest-numa-nodes without error",
			version:              "v1.27.16",
			wantKeepPreferOption: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newTopologyTestRuntime(t, tt.version, nil)

			raw, err := rt.GetRawConfig()
			if err != nil {
				t.Fatalf("GetRawConfig() error = %v", err)
			}

			rendered := string(raw)
			if !strings.Contains(rendered, "topologyManagerPolicy: best-effort") {
				t.Fatalf("rendered config missing topologyManagerPolicy: best-effort:\n%s", rendered)
			}
			if !strings.Contains(rendered, "topologyManagerScope: container") {
				t.Fatalf("rendered config missing topologyManagerScope: container:\n%s", rendered)
			}

			parsed, err := types.LoadKubeadmConfigs(rendered, false, decode.CRDFromString)
			if err != nil {
				t.Fatalf("LoadKubeadmConfigs(rendered) error = %v", err)
			}
			if parsed.KubeletConfiguration.TopologyManagerPolicy != "best-effort" {
				t.Fatalf("parsed TopologyManagerPolicy = %q, want %q", parsed.KubeletConfiguration.TopologyManagerPolicy, "best-effort")
			}
			if parsed.KubeletConfiguration.TopologyManagerScope != "container" {
				t.Fatalf("parsed TopologyManagerScope = %q, want %q", parsed.KubeletConfiguration.TopologyManagerScope, "container")
			}

			if tt.wantKeepPreferOption {
				if !strings.Contains(rendered, `prefer-closest-numa-nodes: "true"`) {
					t.Fatalf("rendered config for %s missing prefer-closest-numa-nodes: \"true\":\n%s", tt.version, rendered)
				}
				if got := parsed.KubeletConfiguration.TopologyManagerPolicyOptions[types.TopologyManagerPreferClosestNUMANodesOption]; got != "true" {
					t.Fatalf("parsed prefer-closest-numa-nodes = %q, want %q", got, "true")
				}
			} else {
				if strings.Contains(rendered, types.TopologyManagerPreferClosestNUMANodesOption) {
					t.Fatalf("rendered config for %s should not contain %q:\n%s", tt.version, types.TopologyManagerPreferClosestNUMANodesOption, rendered)
				}
				if strings.Contains(rendered, "topologyManagerPolicyOptions:") {
					t.Fatalf("rendered config for %s should omit empty topologyManagerPolicyOptions:\n%s", tt.version, rendered)
				}
				if parsed.KubeletConfiguration.TopologyManagerPolicyOptions != nil {
					t.Fatalf("parsed TopologyManagerPolicyOptions = %#v, want nil", parsed.KubeletConfiguration.TopologyManagerPolicyOptions)
				}
			}
		})
	}
}

func TestGetRawConfigRespectsClusterfileTopologyManagerOverrides(t *testing.T) {
	tests := []struct {
		name        string
		clusterfile string
		wantPolicy  string
		wantScope   string
		wantOptions map[string]string
	}{
		{
			name: "override policy to none",
			clusterfile: `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: none
`,
			wantPolicy: "none",
			wantScope:  "container",
			wantOptions: map[string]string{
				types.TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name: "override policy to single-numa-node and scope to pod",
			clusterfile: `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: single-numa-node
topologyManagerScope: pod
`,
			wantPolicy: "single-numa-node",
			wantScope:  "pod",
			wantOptions: map[string]string{
				types.TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name: "override prefer-closest-numa-nodes to false",
			clusterfile: `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "false"
`,
			wantPolicy: "best-effort",
			wantScope:  "container",
			wantOptions: map[string]string{
				types.TopologyManagerPreferClosestNUMANodesOption: "false",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userKC, err := types.LoadKubeadmConfigs(tt.clusterfile, false, decode.CRDFromString)
			if err != nil {
				t.Fatalf("LoadKubeadmConfigs(clusterfile) error = %v", err)
			}

			rt := newTopologyTestRuntime(t, "v1.36.8", userKC)
			raw, err := rt.GetRawConfig()
			if err != nil {
				t.Fatalf("GetRawConfig() error = %v", err)
			}

			parsed, err := types.LoadKubeadmConfigs(string(raw), false, decode.CRDFromString)
			if err != nil {
				t.Fatalf("LoadKubeadmConfigs(rendered) error = %v", err)
			}
			if got := parsed.KubeletConfiguration.TopologyManagerPolicy; got != tt.wantPolicy {
				t.Fatalf("TopologyManagerPolicy = %q, want %q", got, tt.wantPolicy)
			}
			if got := parsed.KubeletConfiguration.TopologyManagerScope; got != tt.wantScope {
				t.Fatalf("TopologyManagerScope = %q, want %q", got, tt.wantScope)
			}
			if got := parsed.KubeletConfiguration.TopologyManagerPolicyOptions; !reflect.DeepEqual(got, tt.wantOptions) {
				t.Fatalf("TopologyManagerPolicyOptions = %#v, want %#v", got, tt.wantOptions)
			}
		})
	}
}

func TestMarshalAndSanitizeKubeletTopologyOptionsGuardPre128(t *testing.T) {
	kubeletDoc := map[string]any{
		"apiVersion":            "kubelet.config.k8s.io/v1beta1",
		"kind":                  "KubeletConfiguration",
		"topologyManagerPolicy": "best-effort",
		"topologyManagerScope":  "container",
		"topologyManagerPolicyOptions": map[string]any{
			types.TopologyManagerPreferClosestNUMANodesOption: "true",
		},
	}

	for _, ver := range []string{"v1.36.8", "v1.34.13", "v1.28.0"} {
		out, err := marshalConfigsForVersion(ver, kubeletDoc)
		if err != nil {
			t.Fatalf("marshalConfigsForVersion(%s) error = %v", ver, err)
		}
		if !strings.Contains(string(out), `prefer-closest-numa-nodes: "true"`) {
			t.Fatalf("marshalConfigsForVersion(%s) should retain prefer-closest-numa-nodes:\n%s", ver, out)
		}
	}

	out127, err := marshalConfigsForVersion("v1.27.16", kubeletDoc)
	if err != nil {
		t.Fatalf("marshalConfigsForVersion(v1.27.16) error = %v", err)
	}
	if strings.Contains(string(out127), types.TopologyManagerPreferClosestNUMANodesOption) {
		t.Fatalf("marshalConfigsForVersion(v1.27.16) should strip prefer-closest-numa-nodes:\n%s", out127)
	}
	if strings.Contains(string(out127), "topologyManagerPolicyOptions:") {
		t.Fatalf("marshalConfigsForVersion(v1.27.16) should omit empty topologyManagerPolicyOptions:\n%s", out127)
	}
	if !strings.Contains(string(out127), "topologyManagerPolicy: best-effort") ||
		!strings.Contains(string(out127), "topologyManagerScope: container") {
		t.Fatalf("marshalConfigsForVersion(v1.27.16) should preserve policy and scope:\n%s", out127)
	}

	sanitized, err := sanitizeKubeletConfigForVersion([]byte(`apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: best-effort
topologyManagerScope: container
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "true"
`), "v1.27.16")
	if err != nil {
		t.Fatalf("sanitizeKubeletConfigForVersion(v1.27.16) error = %v", err)
	}
	if strings.Contains(string(sanitized), types.TopologyManagerPreferClosestNUMANodesOption) {
		t.Fatalf("sanitizeKubeletConfigForVersion(v1.27.16) should strip prefer-closest-numa-nodes:\n%s", sanitized)
	}
	if !strings.Contains(string(sanitized), "topologyManagerPolicy: best-effort") {
		t.Fatalf("sanitizeKubeletConfigForVersion(v1.27.16) should preserve topologyManagerPolicy:\n%s", sanitized)
	}
}
