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

package types

import (
	"reflect"
	"testing"

	"github.com/labring/sealos/pkg/runtime/decode"
)

func TestDefaultKubeadmConfigIncludesTopologyManagerBaseline(t *testing.T) {
	kc, err := LoadKubeadmConfigs(DefaultKubeadmInitConfiguration(), false, decode.CRDFromString)
	if err != nil {
		t.Fatalf("LoadKubeadmConfigs(DefaultKubeadmInitConfiguration) error = %v", err)
	}

	if got := kc.KubeletConfiguration.TopologyManagerPolicy; got != "best-effort" {
		t.Fatalf("TopologyManagerPolicy = %q, want %q", got, "best-effort")
	}
	if got := kc.KubeletConfiguration.TopologyManagerScope; got != "container" {
		t.Fatalf("TopologyManagerScope = %q, want %q", got, "container")
	}
	if got := kc.KubeletConfiguration.TopologyManagerPolicyOptions[TopologyManagerPreferClosestNUMANodesOption]; got != "true" {
		t.Fatalf("TopologyManagerPolicyOptions[%q] = %q, want %q", TopologyManagerPreferClosestNUMANodesOption, got, "true")
	}
}

func TestTopologyManagerClusterfileOverridesDefaults(t *testing.T) {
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
				TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name: "override policy to restricted and scope to pod",
			clusterfile: `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: restricted
topologyManagerScope: pod
`,
			wantPolicy: "restricted",
			wantScope:  "pod",
			wantOptions: map[string]string{
				TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name: "override policy to single-numa-node",
			clusterfile: `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: single-numa-node
`,
			wantPolicy: "single-numa-node",
			wantScope:  "container",
			wantOptions: map[string]string{
				TopologyManagerPreferClosestNUMANodesOption: "true",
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
				TopologyManagerPreferClosestNUMANodesOption: "false",
			},
		},
		{
			name: "override all topology manager fields",
			clusterfile: `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: single-numa-node
topologyManagerScope: pod
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "false"
`,
			wantPolicy: "single-numa-node",
			wantScope:  "pod",
			wantOptions: map[string]string{
				TopologyManagerPreferClosestNUMANodesOption: "false",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userKC, err := LoadKubeadmConfigs(tt.clusterfile, false, decode.CRDFromString)
			if err != nil {
				t.Fatalf("LoadKubeadmConfigs(clusterfile) error = %v", err)
			}
			origOpts := map[string]string(nil)
			if userKC.KubeletConfiguration.TopologyManagerPolicyOptions != nil {
				origOpts = make(map[string]string, len(userKC.KubeletConfiguration.TopologyManagerPolicyOptions))
				for k, v := range userKC.KubeletConfiguration.TopologyManagerPolicyOptions {
					origOpts[k] = v
				}
			}

			kc := NewKubeadmConfig()
			// Run merge twice to verify repeated merges (e.g. multi-node joins)
			// never mutate userKC or allow defaults to win over user overrides.
			for pass := 0; pass < 2; pass++ {
				if err := kc.Merge(""); err != nil {
					t.Fatalf("pass %d: Merge(\"\") error = %v", pass, err)
				}
				if err := kc.LoadFromClusterfile(userKC); err != nil {
					t.Fatalf("pass %d: LoadFromClusterfile() error = %v", pass, err)
				}

				if got := kc.KubeletConfiguration.TopologyManagerPolicy; got != tt.wantPolicy {
					t.Fatalf("pass %d: TopologyManagerPolicy = %q, want %q", pass, got, tt.wantPolicy)
				}
				if got := kc.KubeletConfiguration.TopologyManagerScope; got != tt.wantScope {
					t.Fatalf("pass %d: TopologyManagerScope = %q, want %q", pass, got, tt.wantScope)
				}
				if got := kc.KubeletConfiguration.TopologyManagerPolicyOptions; !reflect.DeepEqual(got, tt.wantOptions) {
					t.Fatalf("pass %d: TopologyManagerPolicyOptions = %#v, want %#v", pass, got, tt.wantOptions)
				}
				if !reflect.DeepEqual(userKC.KubeletConfiguration.TopologyManagerPolicyOptions, origOpts) {
					t.Fatalf("pass %d: userKC.TopologyManagerPolicyOptions was mutated: got %#v, want %#v", pass, userKC.KubeletConfiguration.TopologyManagerPolicyOptions, origOpts)
				}
			}
		})
	}
}

func TestFinalizeKubeletTopologyManagerConfigurationByVersion(t *testing.T) {
	tests := []struct {
		name        string
		version     string
		extraOption bool
		wantOptions map[string]string
	}{
		{
			name:    "v1.36.8 keeps prefer-closest-numa-nodes",
			version: "v1.36.8",
			wantOptions: map[string]string{
				TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name:    "v1.34.13 keeps prefer-closest-numa-nodes",
			version: "v1.34.13",
			wantOptions: map[string]string{
				TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name:    "v1.28.0 keeps prefer-closest-numa-nodes",
			version: "v1.28.0",
			wantOptions: map[string]string{
				TopologyManagerPreferClosestNUMANodesOption: "true",
			},
		},
		{
			name:        "v1.27.16 strips prefer-closest-numa-nodes and sets map to nil",
			version:     "v1.27.16",
			wantOptions: nil,
		},
		{
			name:        "v1.27.16 strips prefer-closest-numa-nodes while preserving other options",
			version:     "v1.27.16",
			extraOption: true,
			wantOptions: map[string]string{
				"max-allowable-numa-nodes": "8",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kc, err := LoadKubeadmConfigs(DefaultKubeadmInitConfiguration(), false, decode.CRDFromString)
			if err != nil {
				t.Fatalf("LoadKubeadmConfigs() error = %v", err)
			}
			if tt.extraOption {
				kc.KubeletConfiguration.TopologyManagerPolicyOptions["max-allowable-numa-nodes"] = "8"
			}

			kc.SetKubeVersion(tt.version)
			kc.FinalizeFeatureGatesConfiguration()

			if got := kc.KubeletConfiguration.TopologyManagerPolicy; got != "best-effort" {
				t.Fatalf("TopologyManagerPolicy = %q, want %q", got, "best-effort")
			}
			if got := kc.KubeletConfiguration.TopologyManagerScope; got != "container" {
				t.Fatalf("TopologyManagerScope = %q, want %q", got, "container")
			}
			if got := kc.KubeletConfiguration.TopologyManagerPolicyOptions; !reflect.DeepEqual(got, tt.wantOptions) {
				t.Fatalf("TopologyManagerPolicyOptions = %#v, want %#v", got, tt.wantOptions)
			}
		})
	}
}
