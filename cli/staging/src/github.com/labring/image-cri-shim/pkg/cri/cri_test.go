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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	utilsexec "k8s.io/utils/exec"
	fakeexec "k8s.io/utils/exec/testing"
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
		{
			name: "containerd 2.x version 3 custom non-runc default runtime systemd",
			content: `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'crun'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = false
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.crun.options]
    SystemdCgroup = true
`,
			want: DefaultSystemdCgroupDriver,
		},
		{
			name: "containerd 2.x version 3 custom default runtime missing does not fallback to v2",
			content: `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'crun'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = true
[plugins."io.containerd.grpc.v1.cri".containerd]
  default_runtime_name = "runc"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
    SystemdCgroup = true
`,
			want: DefaultCgroupDriver,
		},
		{
			name: "containerd 2.x version 3 omitted SystemdCgroup defaults to cgroupfs",
			content: `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'runc'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
    runtime_type = 'io.containerd.runc.v2'
`,
			want: DefaultCgroupDriver,
		},
		{
			name: "v2 and v3 coexist with version 3 strictly uses v3",
			content: `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'runc'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = false
[plugins."io.containerd.grpc.v1.cri".containerd]
  default_runtime_name = "runc"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
    SystemdCgroup = true
`,
			want: DefaultCgroupDriver,
		},
		{
			name: "v2 and v3 coexist with version 2 strictly uses v2 systemd",
			content: `version = 2
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'runc'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = false
[plugins."io.containerd.grpc.v1.cri".containerd]
  default_runtime_name = "runc"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
    SystemdCgroup = true
`,
			want: DefaultSystemdCgroupDriver,
		},
		{
			name: "v2 and v3 coexist with version 2 strictly uses v2 cgroupfs",
			content: `version = 2
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'runc'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = true
[plugins."io.containerd.grpc.v1.cri".containerd]
  default_runtime_name = "runc"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
    SystemdCgroup = false
`,
			want: DefaultCgroupDriver,
		},
		{
			name: "version omitted prefers v3 over v2 when v3 configured",
			content: `[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'crun'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.crun.options]
    SystemdCgroup = false
[plugins."io.containerd.grpc.v1.cri".containerd]
  default_runtime_name = "runc"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
    SystemdCgroup = true
`,
			want: DefaultCgroupDriver,
		},
		{
			name: "version omitted falls back to v2 when only v2 configured",
			content: `[plugins."io.containerd.grpc.v1.cri".containerd]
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

func newFakeRunningExec(crictlBin string) *fakeexec.FakeExec {
	return &fakeexec.FakeExec{
		LookPathFunc: func(file string) (string, error) {
			if file == "crictl" && crictlBin != "" {
				return crictlBin, nil
			}
			return "", errors.New("not found")
		},
		CommandScript: []fakeexec.FakeCommandAction{
			func(cmd string, args ...string) utilsexec.Cmd {
				return &fakeexec.FakeCmd{
					CombinedOutputScript: []fakeexec.FakeAction{
						func() ([]byte, []byte, error) {
							return []byte(`{"status":{}}`), nil, nil
						},
					},
				}
			},
		},
	}
}

func TestContainerdCGroupDriverCustomConfigAndFailClosed(t *testing.T) {
	t.Run("explicit custom containerd 2.x config succeeds", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "sealos-config.toml")
		content := `version = 3
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'runc'
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = true
`
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		rt, err := NewContainerRuntime(newFakeRunningExec("/usr/bin/crictl"), CRISocketSealosContainerd, cfgPath)
		if err != nil {
			t.Fatalf("NewContainerRuntime() error = %v", err)
		}
		driver, err := rt.CGroupDriver()
		if err != nil {
			t.Fatalf("CGroupDriver() error = %v", err)
		}
		if driver != DefaultSystemdCgroupDriver {
			t.Fatalf("CGroupDriver() = %q, want %q", driver, DefaultSystemdCgroupDriver)
		}
	})

	t.Run("explicit missing config fails closed instead of reading host config", func(t *testing.T) {
		missingCfg := filepath.Join(t.TempDir(), "does-not-exist.toml")
		rt, err := NewContainerRuntime(newFakeRunningExec("/usr/bin/crictl"), CRISocketSealosContainerd, missingCfg)
		if err != nil {
			t.Fatalf("NewContainerRuntime() error = %v", err)
		}
		_, err = rt.CGroupDriver()
		if err == nil {
			t.Fatal("expected CGroupDriver() to fail closed when explicit --config does not exist")
		}
		if !strings.Contains(err.Error(), missingCfg) {
			t.Fatalf("error = %v, want missing config path %q mentioned", err, missingCfg)
		}
	})

	t.Run("isolated socket with empty --config fails closed when isolated config.toml missing", func(t *testing.T) {
		origCfgPath := sealosContainerdConfigPath
		t.Cleanup(func() { sealosContainerdConfigPath = origCfgPath })

		missingIsolatedCfg := filepath.Join(t.TempDir(), "sealos-containerd", "config.toml")
		sealosContainerdConfigPath = missingIsolatedCfg

		rt, err := NewContainerRuntime(newFakeRunningExec("/usr/bin/crictl"), CRISocketSealosContainerd, "")
		if err != nil {
			t.Fatalf("NewContainerRuntime() error = %v", err)
		}
		_, err = rt.CGroupDriver()
		if err == nil {
			t.Fatal("expected CGroupDriver() to fail closed when isolated socket is used with empty --config and missing isolated config.toml")
		}
		if !strings.Contains(err.Error(), missingIsolatedCfg) {
			t.Fatalf("error = %v, want missing isolated config path %q mentioned", err, missingIsolatedCfg)
		}
	})
}

func TestDetectCRISocketIsolatedPriorityAndPreferred(t *testing.T) {
	t.Run("prioritizes sealos-containerd when host containerd also exists", func(t *testing.T) {
		sockets := map[string]bool{
			CRISocketContainerd:       true,
			CRISocketSealosContainerd: true,
		}
		got, err := detectCRISocketImpl(func(p string) bool { return sockets[p] }, defaultKnownCRISockets)
		if err != nil {
			t.Fatalf("detectCRISocketImpl() error = %v", err)
		}
		if got != CRISocketSealosContainerd {
			t.Fatalf("detectCRISocketImpl() = %q, want %q", got, CRISocketSealosContainerd)
		}
	})

	t.Run("falls back to single host containerd when sealos socket absent", func(t *testing.T) {
		sockets := map[string]bool{
			CRISocketContainerd: true,
		}
		got, err := detectCRISocketImpl(func(p string) bool { return sockets[p] }, defaultKnownCRISockets)
		if err != nil {
			t.Fatalf("detectCRISocketImpl() error = %v", err)
		}
		if got != CRISocketContainerd {
			t.Fatalf("detectCRISocketImpl() = %q, want %q", got, CRISocketContainerd)
		}
	})

	t.Run("errors on multiple legacy sockets when sealos socket absent", func(t *testing.T) {
		sockets := map[string]bool{
			CRISocketContainerd: true,
			CRISocketDocker:     true,
		}
		_, err := detectCRISocketImpl(func(p string) bool { return sockets[p] }, defaultKnownCRISockets)
		if err == nil || !strings.Contains(err.Error(), "found multiple CRI sockets") {
			t.Fatalf("expected multi-socket error, got %v", err)
		}
	})

	t.Run("preferred socket succeeds when present and fails closed when missing", func(t *testing.T) {
		sockets := map[string]bool{
			CRISocketSealosContainerd: true,
		}
		got, err := detectCRISocketWithPreferredImpl(
			func(p string) bool { return sockets[p] },
			"unix://"+CRISocketSealosContainerd,
			defaultKnownCRISockets,
		)
		if err != nil {
			t.Fatalf("detectCRISocketWithPreferredImpl() error = %v", err)
		}
		if got != CRISocketSealosContainerd {
			t.Fatalf("got %q, want %q", got, CRISocketSealosContainerd)
		}

		_, err = detectCRISocketWithPreferredImpl(
			func(p string) bool { return sockets[p] },
			"/run/nonexistent.sock",
			defaultKnownCRISockets,
		)
		if err == nil || !strings.Contains(err.Error(), "/run/nonexistent.sock") {
			t.Fatalf("expected missing preferred socket error, got %v", err)
		}
	})
}

func TestResolveCrictlBinaryIsolated(t *testing.T) {
	origPath := sealosCrictlPath
	t.Cleanup(func() { sealosCrictlPath = origPath })

	fakeCrictl := filepath.Join(t.TempDir(), "crictl")
	if err := os.WriteFile(fakeCrictl, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake crictl: %v", err)
	}
	sealosCrictlPath = fakeCrictl

	// Even when crictl is NOT in $PATH, isolated sealos-containerd finds /opt/sealos-cri/bin/crictl.
	execer := newFakeRunningExec("")
	rt, err := NewContainerRuntime(execer, CRISocketSealosContainerd, "")
	if err != nil {
		t.Fatalf("NewContainerRuntime() error = %v", err)
	}
	crt, ok := rt.(*ContainerdRuntime)
	if !ok {
		t.Fatalf("expected *ContainerdRuntime, got %T", rt)
	}
	if crt.crictlBin != fakeCrictl {
		t.Fatalf("crictlBin = %q, want %q", crt.crictlBin, fakeCrictl)
	}
}
