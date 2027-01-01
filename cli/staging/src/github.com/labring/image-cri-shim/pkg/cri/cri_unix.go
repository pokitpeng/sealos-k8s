//go:build !windows

/*
Copyright 2019 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

Modified Notice (sealos-k8s, 2026-12-31):
- Added isolated sealos-containerd socket, config, and crictl path constants.
*/

package cri

import (
	"os"
)

const (
	// CRISocketSealosContainerd is the isolated sealos-containerd CRI endpoint
	CRISocketSealosContainerd = "/run/sealos-containerd/containerd.sock"
	// DefaultSealosContainerdConfig is the isolated sealos-containerd config file
	DefaultSealosContainerdConfig = "/etc/sealos-containerd/config.toml"
	// DefaultSealosCrictlPath is the isolated crictl binary installed by sealos-k8s
	DefaultSealosCrictlPath = "/opt/sealos-cri/bin/crictl"
	// CRISocketContainerd is the containerd CRI endpoint
	CRISocketContainerd = "/run/containerd/containerd.sock"
	// CRISocketCRIO is the cri-o CRI endpoint
	CRISocketCRIO = "/var/run/crio/crio.sock"
	// CRISocketDocker is the cri-dockerd CRI endpoint
	CRISocketDocker = "/var/run/cri-dockerd.sock"
	// DefaultCRISocket defines the default CRI socket
	DefaultCRISocket = CRISocketContainerd
)

// isExistingSocket checks if path exists and is domain socket
func isExistingSocket(path string) bool {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return false
	}

	return fileInfo.Mode()&os.ModeSocket != 0
}
