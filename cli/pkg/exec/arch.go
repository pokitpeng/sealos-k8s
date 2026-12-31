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

package exec

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	v2 "github.com/labring/sealos/pkg/types/v1beta1"
)

// NormalizeSupportedArch normalizes uname -m / OCI architecture names to
// canonical supported cluster architectures ("amd64" or "arm64").
func NormalizeSupportedArch(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("empty architecture output (supported: amd64, arm64)")
	}
	arch := v2.NormalizeArch(trimmed)
	switch arch {
	case string(v2.AMD64), string(v2.ARM64):
		return arch, nil
	default:
		return "", fmt.Errorf("unsupported architecture %q (supported: amd64, arm64)", trimmed)
	}
}

// DetectHostArch probes a single host's CPU architecture via `uname -m`.
func DetectHostArch(execer Interface, host string) (string, error) {
	out, err := execer.Cmd(host, "uname -m")
	if err != nil {
		return "", fmt.Errorf("failed to detect architecture on host %s: %w", host, err)
	}
	arch, err := NormalizeSupportedArch(string(out))
	if err != nil {
		return "", fmt.Errorf("host %s: %w", host, err)
	}
	return arch, nil
}

// DetectHostsArch probes all hosts concurrently via `uname -m` and returns a map
// of host -> normalized arch along with a sorted, deduplicated slice of architectures.
func DetectHostsArch(execer Interface, hosts []string) (map[string]string, []string, error) {
	hostArchMap := make(map[string]string, len(hosts))
	if len(hosts) == 0 {
		return hostArchMap, nil, nil
	}

	seen := make(map[string]struct{}, len(hosts))
	uniqueHosts := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h == "" {
			continue
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		uniqueHosts = append(uniqueHosts, h)
	}

	var (
		mu      sync.Mutex
		archSet = make(map[string]struct{})
		eg      errgroup.Group
	)
	for _, h := range uniqueHosts {
		host := h
		eg.Go(func() error {
			arch, err := DetectHostArch(execer, host)
			if err != nil {
				return err
			}
			mu.Lock()
			hostArchMap[host] = arch
			archSet[arch] = struct{}{}
			mu.Unlock()
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, nil, err
	}

	archs := make([]string, 0, len(archSet))
	for arch := range archSet {
		archs = append(archs, arch)
	}
	sort.Strings(archs)
	return hostArchMap, archs, nil
}
