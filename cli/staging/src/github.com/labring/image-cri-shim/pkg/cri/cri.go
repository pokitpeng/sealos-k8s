/*
Copyright 2018 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

Modified Notice (sealos-k8s, 2026-12-30):
- Updated ContainerdRuntime.processConfigFile to parse containerd 2.x (version = 3)
  CRI runtime plugin configuration (`plugins."io.containerd.cri.v1.runtime"`) in
  addition to legacy containerd 1.x (`plugins."io.containerd.grpc.v1.cri"`).
Modified Notice (sealos-k8s, 2026-12-31):
- Made ContainerdRuntime fail closed when --config is explicitly specified (or when
  using isolated sealos-containerd socket) and the config file does not exist,
  preventing silent fallback to host /etc/containerd/config.toml.
- Added isolated /opt/sealos-cri/bin/crictl lookup support in ContainerdRuntime.
- Prioritized /run/sealos-containerd/containerd.sock in DetectCRISocket and added
  DetectCRISocketWithPreferred for explicit --socket-path verification.
*/

package cri

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"github.com/labring/sealos/pkg/utils/file"
	"github.com/labring/sealos/pkg/utils/logger"
	toml "github.com/pelletier/go-toml"
	utilsexec "k8s.io/utils/exec"
)

// defaultKnownCRISockets holds the set of known CRI endpoints
var defaultKnownCRISockets = []string{
	CRISocketDocker,
	CRISocketContainerd,
	CRISocketCRIO,
}

const (
	DefaultCgroupDriver        = "cgroupfs"
	DefaultSystemdCgroupDriver = "systemd"
)

// ContainerRuntime is an interface for working with container runtimes
type ContainerRuntime interface {
	IsRunning() error
	CGroupDriver() (string, error)
}

// ContainerdRuntime is a struct that interfaces with the CRI
type ContainerdRuntime struct {
	exec           utilsexec.Interface
	criSocket      string
	config         string
	explicitConfig bool
	crictlBin      string
}

var (
	sealosCrictlPath           = DefaultSealosCrictlPath
	sealosContainerdConfigPath = DefaultSealosContainerdConfig
)

func isExecutableFile(p string) bool {
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func resolveCrictlBinary(execer utilsexec.Interface, criSocket string) (string, error) {
	rawSocket := strings.TrimPrefix(strings.TrimSpace(criSocket), "unix://")
	if rawSocket == CRISocketSealosContainerd && isExecutableFile(sealosCrictlPath) {
		return sealosCrictlPath, nil
	}
	if bin, err := execer.LookPath("crictl"); err == nil {
		return bin, nil
	}
	if isExecutableFile(sealosCrictlPath) {
		return sealosCrictlPath, nil
	}
	return "", fmt.Errorf("crictl is required for container runtime: not found in PATH or %s", sealosCrictlPath)
}

// CRIORuntime is a struct that interfaces with the CRI
//

type CRIORuntime struct {
	ContainerdRuntime
}

func (runtime *CRIORuntime) CGroupDriver() (string, error) {
	if err := runtime.IsRunning(); err != nil {
		return "", err
	}
	var outBytes []byte
	var err error
	driverCmd := fmt.Sprintf(
		"crio-status -s %s  info | grep \"cgroup driver\" | awk '{print $3}'",
		runtime.criSocket,
	)
	// nosemgrep: trailofbits.go.invalid-usage-of-modified-variable.invalid-usage-of-modified-variable
	if outBytes, err = runtime.exec.Command("bash", "-c", driverCmd).CombinedOutput(); err != nil {
		return DefaultCgroupDriver, fmt.Errorf(
			"container cgroup driver: output: %s, error: %w",
			string(outBytes),
			err,
		)
	}
	return strings.TrimSpace(string(outBytes)), nil
}

// DockerRuntime is a struct that interfaces with the Docker daemon
type DockerRuntime struct {
	exec utilsexec.Interface
}

// NewContainerRuntime sets up and returns a ContainerRuntime struct
func NewContainerRuntime(
	execer utilsexec.Interface,
	criSocket, config string,
) (ContainerRuntime, error) {
	var runtime ContainerRuntime
	criSocket = strings.TrimSpace(criSocket)
	config = strings.TrimSpace(config)
	explicitConfig := config != ""

	if criSocket != CRISocketDocker {
		crictlBin, err := resolveCrictlBinary(execer, criSocket)
		if err != nil {
			return nil, err
		}
		if criSocket == CRISocketCRIO {
			if _, err := execer.LookPath("crio-status"); err != nil {
				return nil, fmt.Errorf("crio-status is required for container runtime: %w", err)
			}
			runtime = &CRIORuntime{
				ContainerdRuntime{
					exec:           execer,
					criSocket:      criSocket,
					config:         config,
					explicitConfig: explicitConfig,
					crictlBin:      crictlBin,
				},
			}
		} else {
			// !!! temporary work around crictl warning:
			// Using "/var/run/crio/crio.sock" as endpoint is deprecated,
			// please consider using full url format "unix:///var/run/crio/crio.sock"
			if filepath.IsAbs(criSocket) && goruntime.GOOS != "windows" {
				criSocket = "unix://" + criSocket
			}
			runtime = &ContainerdRuntime{
				exec:           execer,
				criSocket:      criSocket,
				config:         config,
				explicitConfig: explicitConfig,
				crictlBin:      crictlBin,
			}
		}
	} else {
		if _, err := execer.LookPath("docker"); err != nil {
			return nil, fmt.Errorf("docker is required for container runtime: %w", err)
		}
		runtime = &DockerRuntime{execer}
	}
	return runtime, nil
}

// IsRunning checks if runtime is running
func (runtime *ContainerdRuntime) IsRunning() error {
	crictlBin := runtime.crictlBin
	if crictlBin == "" {
		crictlBin = "crictl"
	}
	// nosemgrep: trailofbits.go.invalid-usage-of-modified-variable.invalid-usage-of-modified-variable
	cmd := runtime.exec.Command(
		crictlBin,
		"-r",
		runtime.criSocket,
		"info",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf(
			"container runtime is not running: output: %s, error: %w",
			string(out),
			err,
		)
	}
	return nil
}

// IsRunning checks if runtime is running
func (runtime *DockerRuntime) IsRunning() error {
	// nosemgrep: trailofbits.go.invalid-usage-of-modified-variable.invalid-usage-of-modified-variable
	if out, err := runtime.exec.Command("docker", "info").CombinedOutput(); err != nil {
		return fmt.Errorf(
			"container runtime is not running: output: %s, error: %w",
			string(out),
			err,
		)
	}
	return nil
}

func (runtime *DockerRuntime) CGroupDriver() (string, error) {
	if err := runtime.IsRunning(); err != nil {
		return "", err
	}
	var err error
	var out []byte
	// nosemgrep: trailofbits.go.invalid-usage-of-modified-variable.invalid-usage-of-modified-variable
	cmd := runtime.exec.Command(
		"docker",
		"info",
		"--format",
		"{{.CgroupDriver}}",
	)
	if out, err = cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf(
			"container runtime is not running: output: %s, error: %w",
			string(out),
			err,
		)
	}
	return string(out), nil
}

func (runtime *ContainerdRuntime) CGroupDriver() (string, error) {
	if err := runtime.IsRunning(); err != nil {
		return "", err
	}
	if err := runtime.resolveConfigFile(); err != nil {
		return "", err
	}
	return runtime.processConfigFile()
}

func (runtime *ContainerdRuntime) resolveConfigFile() error {
	const defaultConfig = "/etc/containerd/config.toml"
	cfg := strings.TrimSpace(runtime.config)
	if runtime.explicitConfig || cfg != "" {
		if !file.IsExist(cfg) {
			return fmt.Errorf("specified containerd config file %q does not exist", cfg)
		}
		runtime.config = cfg
		return nil
	}
	rawSocket := strings.TrimPrefix(strings.TrimSpace(runtime.criSocket), "unix://")
	if rawSocket == CRISocketSealosContainerd {
		if !file.IsExist(sealosContainerdConfigPath) {
			return fmt.Errorf("isolated sealos-containerd config file %q does not exist", sealosContainerdConfigPath)
		}
		runtime.config = sealosContainerdConfigPath
		return nil
	}
	runtime.config = defaultConfig
	return nil
}

func (runtime *ContainerdRuntime) processConfigFile() (string, error) {
	// Config is a wrapper of server config for printing out.
	type Runtime struct {
		RuntimeType   string `toml:"runtime_type"`
		RuntimeEngine string `toml:"runtime_engine"`
		RuntimeRoot   string `toml:"runtime_root"`
		Options       struct {
			SystemdCgroup bool   `toml:"SystemdCgroup"`
			BinaryName    string `toml:"BinaryName"`
		} `toml:"options"`
	}
	type ContainerdCRI struct {
		Snapshotter        string             `toml:"snapshotter"`
		DefaultRuntimeName string             `toml:"default_runtime_name"`
		Runtimes           map[string]Runtime `toml:"runtimes"`
	}
	type Config struct {
		Version int    `toml:"version"`
		Root    string `toml:"root"`
		Plugins struct {
			IoContainerdCriV1Runtime struct {
				Containerd ContainerdCRI `toml:"containerd"`
			} `toml:"io.containerd.cri.v1.runtime"`
			IoContainerdGrpcV1Cri struct {
				SandboxImage            string        `toml:"sandbox_image"`
				MaxContainerLogLineSize int           `toml:"max_container_log_line_size"`
				MaxConcurrentDownloads  int           `toml:"max_concurrent_downloads"`
				Containerd              ContainerdCRI `toml:"containerd"`
			} `toml:"io.containerd.grpc.v1.cri"`
		} `toml:"plugins"`
	}
	hasCRIConfig := func(c ContainerdCRI) bool {
		return c.DefaultRuntimeName != "" || len(c.Runtimes) > 0
	}
	detectFromCRI := func(c ContainerdCRI) string {
		defaultRuntime := c.DefaultRuntimeName
		if defaultRuntime == "" {
			defaultRuntime = "runc"
		}
		containerRuntime, ok := c.Runtimes[defaultRuntime]
		if !ok {
			return DefaultCgroupDriver
		}
		if containerRuntime.Options.SystemdCgroup {
			return DefaultSystemdCgroupDriver
		}
		return DefaultCgroupDriver
	}

	config := &Config{}
	if file.IsExist(runtime.config) {
		data, err := os.ReadFile(runtime.config)
		if err != nil {
			return "", err
		}
		err = toml.Unmarshal(data, config)
		if err != nil {
			return "", err
		}
		v3CRI := config.Plugins.IoContainerdCriV1Runtime.Containerd
		v2CRI := config.Plugins.IoContainerdGrpcV1Cri.Containerd
		switch {
		case config.Version >= 3:
			return detectFromCRI(v3CRI), nil
		case config.Version == 2:
			return detectFromCRI(v2CRI), nil
		default:
			// Version omitted (0) or legacy: prefer v3 schema if configured, otherwise v2.
			if hasCRIConfig(v3CRI) {
				return detectFromCRI(v3CRI), nil
			}
			if hasCRIConfig(v2CRI) {
				return detectFromCRI(v2CRI), nil
			}
		}
	}
	return DefaultCgroupDriver, nil
}

// detectCRISocketImpl is separated out only for test purposes, DON'T call it directly, use DetectCRISocket instead
func detectCRISocketImpl(isSocket func(string) bool, knownCRISockets []string) (string, error) {
	if isSocket(CRISocketSealosContainerd) {
		return CRISocketSealosContainerd, nil
	}
	foundCRISockets := []string{}

	for _, socket := range knownCRISockets {
		if isSocket(socket) {
			foundCRISockets = append(foundCRISockets, socket)
		}
	}
	logger.Debug("knownCRISockets: %+v,foundCRISockets: %+v", knownCRISockets, foundCRISockets)
	switch len(foundCRISockets) {
	case 0:
		// Fall back to the default socket if no CRI is detected, we can error out later on if we need it
		return DefaultCRISocket, nil
	case 1:
		// Precisely one CRI found, use that
		return foundCRISockets[0], nil
	default:
		// Multiple CRIs installed?
		return "", fmt.Errorf(
			"found multiple CRI sockets, please use --cri-socket to select one: %s",
			strings.Join(foundCRISockets, ", "),
		)
	}
}

func detectCRISocketWithPreferredImpl(isSocket func(string) bool, preferred string, knownCRISockets []string) (string, error) {
	preferred = strings.TrimPrefix(strings.TrimSpace(preferred), "unix://")
	if preferred != "" {
		if !isSocket(preferred) {
			return "", fmt.Errorf("specified CRI socket %q does not exist or is not a socket", preferred)
		}
		return preferred, nil
	}
	return detectCRISocketImpl(isSocket, knownCRISockets)
}

// DetectCRISocket uses a list of known CRI sockets to detect one, prioritizing
// the isolated sealos-containerd socket when present.
func DetectCRISocket() (string, error) {
	return detectCRISocketImpl(isExistingSocket, defaultKnownCRISockets)
}

// DetectCRISocketWithPreferred returns the preferred CRI socket if specified
// and present (failing closed if missing), otherwise falls back to DetectCRISocket.
func DetectCRISocketWithPreferred(preferred string) (string, error) {
	return detectCRISocketWithPreferredImpl(isExistingSocket, preferred, defaultKnownCRISockets)
}
