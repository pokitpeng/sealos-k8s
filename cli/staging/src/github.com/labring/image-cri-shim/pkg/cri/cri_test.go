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

package cri

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContainerdProcessConfigFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name: "containerd 2.x version 3 systemd cgroup",
			content: `version = 3
[plugins]
  [plugins.'io.containerd.cri.v1.runtime']
    disable_apparmor = false
    [plugins.'io.containerd.cri.v1.runtime'.containerd]
      default_runtime_name = 'runc'
      [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
        runtime_type = 'io.containerd.runc.v2'
        [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
          SystemdCgroup = true
`,
			want: DefaultSystemdCgroupDriver,
		},
		{
			name: "containerd 2.x version 3 implicit default runc",
			content: `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
  SystemdCgroup = true
`,
			want: DefaultSystemdCgroupDriver,
		},
		{
			name: "containerd 2.x version 3 cgroupfs",
			content: `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'runc'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = false
`,
			want: DefaultCgroupDriver,
		},
		{
			name: "containerd 1.x version 2 systemd cgroup",
			content: `version = 2
[plugins."io.containerd.grpc.v1.cri".containerd]
  default_runtime_name = "runc"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
    SystemdCgroup = true
`,
			want: DefaultSystemdCgroupDriver,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(cfgPath, []byte(tt.content), 0o600); err != nil {
				t.Fatalf("write config.toml: %v", err)
			}
			rt := &ContainerdRuntime{config: cfgPath}
			got, err := rt.processConfigFile()
			if err != nil {
				t.Fatalf("processConfigFile() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("processConfigFile() = %q, want %q", got, tt.want)
			}
		})
	}
}
