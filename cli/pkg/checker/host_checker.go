// Copyright © 2021 Alibaba Group Holding Ltd.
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
//
// Modified Notice (sealos-k8s, 2026-12-31):
// - Replaced blanket host containerd/docker rejection in ContainerdChecker with
//   targeted conflict preflight checks for isolated sealos-containerd coexistence:
//   (1) isolated runtime & Kubernetes residue checks (allowing host Docker /
//   system containerd), (2) role-aware Kubernetes & registry port occupancy
//   checks, and (3) host route / Docker bridge CIDR overlap checks against
//   cluster PodSubnet and ServiceSubnet.
// Modified Notice (sealos-k8s, 2027-01-01):
// - Honor cluster.Spec.Env override for SEALOS_SYS_CRI_ENDPOINT prior to mounted
//   rootfs fallback in resolveContainerdCheckerOptions.
// - Converged worker port checks to 10248/10250/10256 (moving 10251/10252/10257/10259
//   to control-plane checks), switched ss probe to `ss -Htnl`, and added WARN log
//   when both ss and lsof are absent.

package checker

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"golang.org/x/exp/slices"

	"github.com/labring/sealos/pkg/exec"
	"github.com/labring/sealos/pkg/ssh"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/confirm"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/maps"
)

const (
	DefaultPodSubnet         = "100.64.0.0/10"
	DefaultServiceSubnet     = "10.96.0.0/22"
	DefaultRegistryPort      = 5000
	DefaultIsolatedCRISocket = "/run/sealos-containerd/containerd.sock"
)

type HostChecker struct {
	IPs []string
}

func (a HostChecker) Check(cluster *v2.Cluster, _ string) error {
	var ipList []string
	if len(cluster.GetMasterIPList())&1 == 0 {
		return confirmNonOddMasters()
	}
	if len(a.IPs) != 0 {
		ipList = a.IPs
	}
	sshClient := ssh.NewCacheClientFromCluster(cluster, false)
	execer, err := exec.New(sshClient)
	if err != nil {
		return err
	}
	if err := checkHostnameUnique(execer, ipList); err != nil {
		return err
	}
	return checkTimeSync(execer, ipList)
}

func NewIPsHostChecker(ips []string) Interface {
	return &HostChecker{IPs: ips}
}

func checkHostnameUnique(s exec.Interface, ipList []string) error {
	logger.Info("checker:hostname %v", ipList)
	hostnameList := map[string]bool{}
	for _, ip := range ipList {
		hostname, err := s.CmdToString(ip, "hostname", "")
		if err != nil {
			return fmt.Errorf("failed to get host %s hostname, %v", ip, err)
		}

		if hostnameList[hostname] {
			return fmt.Errorf("hostname cannot be repeated, please set different hostname")
		}
		hostnameList[hostname] = true
	}
	return nil
}

// Check whether the node time is synchronized
func checkTimeSync(s exec.Interface, ipList []string) error {
	logger.Info("checker:timeSync %v", ipList)
	for _, ip := range ipList {
		timestamp, err := s.CmdToString(ip, "date +%s", "")
		if err != nil {
			return fmt.Errorf("failed to get %s timestamp, %v", ip, err)
		}
		ts, err := strconv.Atoi(timestamp)
		if err != nil {
			return fmt.Errorf("failed to reverse timestamp %s, %v", timestamp, err)
		}
		timeDiff := time.Since(time.Unix(int64(ts), 0)).Seconds()
		if timeDiff <= -5 || timeDiff >= 5 {
			return fmt.Errorf("the time of %s node is not synchronized, the time difference is %.2f seconds", ip, timeDiff)
		}
	}
	return nil
}

func confirmNonOddMasters() error {
	prompt := "Warning: Using an even number of master nodes is a risky operation and can lead to reduced high availability and potential resource wastage. " +
		"It is strongly recommended to use an odd number of master nodes for optimal cluster stability. " +
		"Are you sure you want to proceed?"
	cancel := "The number of masters needs to be set to an odd number."
	yes, err := confirm.Confirm(prompt, cancel)
	if err != nil {
		return err
	}
	if !yes {
		return errors.New("cancelled")
	}
	return nil
}

// ContainerdCheckerOptions carries optional cluster networking, role, and
// registry context for preflight conflict checks.
type ContainerdCheckerOptions struct {
	PodSubnet     string
	ServiceSubnet string
	RegistryPort  string
	MasterIPs     []string
	RegistryIPs   []string
	CRIEndpoint   string
}

type ContainerdChecker struct {
	IPs     []string
	Options ContainerdCheckerOptions
	execer  exec.Interface
}

func NewContainerdChecker(ips []string) Interface {
	return &ContainerdChecker{IPs: ips}
}

func NewContainerdCheckerWithOptions(ips []string, opts ContainerdCheckerOptions) Interface {
	return &ContainerdChecker{
		IPs:     ips,
		Options: opts,
	}
}

func (a ContainerdChecker) Check(cluster *v2.Cluster, _ string) error {
	var ipList []string
	if len(a.IPs) != 0 {
		ipList = a.IPs
	}
	if len(ipList) == 0 {
		return nil
	}
	execer := a.execer
	if execer == nil {
		sshClient := ssh.NewCacheClientFromCluster(cluster, false)
		var err error
		execer, err = exec.New(sshClient)
		if err != nil {
			return err
		}
	}
	opts := resolveContainerdCheckerOptions(cluster, a.Options)
	return checkIsolatedHostConflicts(execer, ipList, opts)
}

func resolveContainerdCheckerOptions(cluster *v2.Cluster, opts ContainerdCheckerOptions) ContainerdCheckerOptions {
	resolved := opts
	if strings.TrimSpace(resolved.PodSubnet) == "" {
		resolved.PodSubnet = DefaultPodSubnet
	}
	if strings.TrimSpace(resolved.ServiceSubnet) == "" {
		resolved.ServiceSubnet = DefaultServiceSubnet
	}

	var specEnv map[string]string
	if cluster != nil && len(cluster.Spec.Env) > 0 {
		specEnv = maps.FromSlice(cluster.Spec.Env)
	}

	// Note: during CreateProcessor.Check, cluster.Status.Mounts is not populated yet,
	// so explicit options and cluster.Spec.Env take precedence before rootfs OCI ENV.
	if strings.TrimSpace(resolved.CRIEndpoint) == "" && cluster != nil {
		if ep := strings.TrimSpace(specEnv[v2.ImageCRIEndpointSysKey]); ep != "" {
			resolved.CRIEndpoint = ep
		} else {
			resolved.CRIEndpoint = cluster.GetCRIEndpoint()
		}
	}
	if strings.TrimSpace(resolved.CRIEndpoint) == "" {
		resolved.CRIEndpoint = DefaultIsolatedCRISocket
	}
	resolved.CRIEndpoint = strings.TrimPrefix(strings.TrimSpace(resolved.CRIEndpoint), "unix://")

	if strings.TrimSpace(resolved.RegistryPort) == "" && cluster != nil {
		if p := strings.TrimSpace(specEnv["registryPort"]); p != "" {
			resolved.RegistryPort = p
		} else if root := cluster.GetRootfsImage(); root != nil {
			if p := strings.TrimSpace(root.Env["registryPort"]); p != "" {
				resolved.RegistryPort = p
			}
		}
	}
	if strings.TrimSpace(resolved.RegistryPort) == "" {
		resolved.RegistryPort = strconv.Itoa(DefaultRegistryPort)
	}
	if len(resolved.MasterIPs) == 0 && cluster != nil {
		resolved.MasterIPs = cluster.GetMasterIPAndPortList()
	}
	if len(resolved.RegistryIPs) == 0 && cluster != nil {
		resolved.RegistryIPs = cluster.GetRegistryIPAndPortList()
	}
	return resolved
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func checkIsolatedHostConflicts(s exec.Interface, ipList []string, opts ContainerdCheckerOptions) error {
	logger.Info("checker:isolated-runtime %v", ipList)
	registryPort, err := parsePortOption(opts.RegistryPort)
	if err != nil {
		return fmt.Errorf("invalid registryPort %q: %w", opts.RegistryPort, err)
	}
	podPrefixes, err := parseCIDRList(opts.PodSubnet)
	if err != nil {
		return fmt.Errorf("invalid cluster podSubnet %q: %w", opts.PodSubnet, err)
	}
	servicePrefixes, err := parseCIDRList(opts.ServiceSubnet)
	if err != nil {
		return fmt.Errorf("invalid cluster serviceSubnet %q: %w", opts.ServiceSubnet, err)
	}

	for _, ip := range ipList {
		if err := checkHostResidue(s, ip, opts.CRIEndpoint); err != nil {
			return err
		}
		isMaster := slices.Contains(opts.MasterIPs, ip)
		isRegistry := slices.Contains(opts.RegistryIPs, ip)
		if err := checkHostPorts(s, ip, isMaster, isRegistry, registryPort); err != nil {
			return err
		}
		if err := checkHostCIDROverlap(s, ip, podPrefixes, servicePrefixes); err != nil {
			return err
		}
	}
	return nil
}

func buildResidueCheckCmd(criSocket string) string {
	quotedSock := shellSingleQuote(criSocket)
	return fmt.Sprintf(`cri_sock=%s
if command -v systemctl >/dev/null 2>&1; then
  state=$(systemctl is-active sealos-containerd.service 2>/dev/null || true)
  if [ "$state" = "active" ] || [ "$state" = "activating" ] || [ "$state" = "reloading" ]; then echo "SERVICE_ACTIVE:sealos-containerd.service"; fi
  kstate=$(systemctl is-active kubelet.service 2>/dev/null || true)
  if [ "$kstate" = "active" ] || [ "$kstate" = "activating" ] || [ "$kstate" = "reloading" ]; then echo "SERVICE_ACTIVE:kubelet.service"; fi
fi
if [ -e /etc/systemd/system/sealos-containerd.service ] || [ -L /etc/systemd/system/sealos-containerd.service ]; then echo "UNIT_EXISTS:/etc/systemd/system/sealos-containerd.service"; fi
if [ -e "$cri_sock" ] || [ -S "$cri_sock" ] || [ -L "$cri_sock" ]; then echo "SOCKET_EXISTS:$cri_sock"; fi
if [ -e /etc/kubernetes/admin.conf ] || [ -L /etc/kubernetes/admin.conf ]; then echo "FILE_EXISTS:/etc/kubernetes/admin.conf"; fi
if [ -e /etc/kubernetes/kubelet.conf ] || [ -L /etc/kubernetes/kubelet.conf ]; then echo "FILE_EXISTS:/etc/kubernetes/kubelet.conf"; fi
true`, quotedSock)
}

func checkHostResidue(s exec.Interface, ip, criSocket string) error {
	out, err := s.Cmd(ip, buildResidueCheckCmd(criSocket))
	if err != nil {
		return fmt.Errorf("failed to check isolated runtime and Kubernetes residue on %s: %w", ip, err)
	}
	var findings []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			findings = append(findings, line)
		}
	}
	if len(findings) > 0 {
		return fmt.Errorf(
			"isolated runtime or existing Kubernetes residue detected on %s (%s); run 'sealos reset' or clean up the residual services/files before retrying",
			ip,
			strings.Join(findings, ", "),
		)
	}
	return nil
}

const (
	listenPortsToolMissingMarker = "SEALOS_PORT_CHECK_TOOL_MISSING"
	listenPortsCheckCmd          = `if command -v ss >/dev/null 2>&1; then ss -Htnl 2>/dev/null; elif command -v lsof >/dev/null 2>&1; then lsof -nP -iTCP -sTCP:LISTEN 2>/dev/null; else echo "SEALOS_PORT_CHECK_TOOL_MISSING"; fi; true`
)

func parsePortOption(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultRegistryPort, nil
	}
	p, err := strconv.Atoi(raw)
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("port must be an integer between 1 and 65535")
	}
	return p, nil
}

func extractPortFromAddr(addr string) (int, bool) {
	addr = strings.TrimSpace(addr)
	idx := strings.LastIndex(addr, ":")
	if idx < 0 || idx+1 >= len(addr) {
		return 0, false
	}
	p, err := strconv.Atoi(addr[idx+1:])
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}

func parseListeningTCPPorts(output string) map[int]string {
	ports := make(map[int]string)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		// ss -Htnl format: LISTEN 0 4096 0.0.0.0:6443 0.0.0.0:*
		if strings.EqualFold(fields[0], "LISTEN") && len(fields) >= 4 {
			if p, ok := extractPortFromAddr(fields[3]); ok {
				ports[p] = fields[3]
			}
			continue
		}
		// lsof -nP -iTCP -sTCP:LISTEN format: <cmd> <pid> <user> <fd> <type> <dev> <size> TCP *:5000 (LISTEN)
		for i, f := range fields {
			if f == "(LISTEN)" && i > 0 {
				if p, ok := extractPortFromAddr(fields[i-1]); ok {
					ports[p] = fields[i-1]
				}
			}
		}
	}
	return ports
}

func checkHostPorts(s exec.Interface, ip string, isMaster, isRegistry bool, registryPort int) error {
	out, err := s.Cmd(ip, listenPortsCheckCmd)
	if err != nil {
		return fmt.Errorf("failed to check listening ports on %s: %w", ip, err)
	}
	outStr := string(out)
	if strings.Contains(outStr, listenPortsToolMissingMarker) {
		logger.Warn("neither 'ss' nor 'lsof' is installed on %s; skipping TCP listening port occupancy check", ip)
		return nil
	}
	occupied := parseListeningTCPPorts(outStr)

	requiredPorts := make([]int, 0, 10)
	if isMaster {
		requiredPorts = append(requiredPorts, 6443, 2379, 2380, 10251, 10252, 10257, 10259)
	}
	requiredPorts = append(requiredPorts, 10248, 10250, 10256)

	var conflicts []string
	for _, p := range requiredPorts {
		if addr, busy := occupied[p]; busy {
			conflicts = append(conflicts, fmt.Sprintf("%d (%s)", p, addr))
		}
	}
	if len(conflicts) > 0 {
		return fmt.Errorf(
			"required Kubernetes port(s) already occupied on %s: %s; stop the conflicting service(s) and retry",
			ip,
			strings.Join(conflicts, ", "),
		)
	}

	if isRegistry && registryPort > 0 {
		if addr, busy := occupied[registryPort]; busy {
			return fmt.Errorf(
				"offline registry port %d (%s) is already occupied on %s; stop the conflicting service or pass --env registryPort=<port> to use another port",
				registryPort,
				addr,
				ip,
			)
		}
	}
	return nil
}

const hostNetworkCIDRsCmd = `ip -o -4 route show 2>/dev/null; ip -o -6 route show 2>/dev/null; ip -o -4 addr show 2>/dev/null; ip -o -6 addr show 2>/dev/null; true`

type hostNetworkCIDR struct {
	Prefix netip.Prefix
	Source string
}

func parseCIDRList(raw string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, p.Masked())
	}
	return prefixes, nil
}

func parseHostNetworkCIDRs(output string) []hostNetworkCIDR {
	var result []hostNetworkCIDR
	seen := make(map[string]struct{})
	addCIDR := func(p netip.Prefix, source string) {
		p = p.Masked()
		if p.Bits() == 0 {
			return
		}
		key := p.String() + "|" + source
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		result = append(result, hostNetworkCIDR{Prefix: p, Source: source})
	}

	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		// ip -o addr show format: "3: docker0 inet 172.17.0.1/16 brd ..."
		if strings.HasSuffix(fields[0], ":") && len(fields) >= 4 && (fields[2] == "inet" || fields[2] == "inet6") {
			ifname := fields[1]
			if p, err := netip.ParsePrefix(fields[3]); err == nil {
				addCIDR(p, "interface "+ifname)
			}
			continue
		}

		// ip -o route show format: "<dest> [via ...] dev <ifname> ..."
		dest := fields[0]
		switch dest {
		case "default", "unreachable", "blackhole", "prohibit", "throw", "multicast", "anycast", "local", "broadcast":
			continue
		}
		var prefix netip.Prefix
		if strings.Contains(dest, "/") {
			p, err := netip.ParsePrefix(dest)
			if err != nil {
				continue
			}
			prefix = p
		} else if addr, err := netip.ParseAddr(dest); err == nil {
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		} else {
			continue
		}
		source := "route"
		for i := 1; i+1 < len(fields); i++ {
			if fields[i] == "dev" {
				source = "route dev " + fields[i+1]
				break
			}
		}
		addCIDR(prefix, source)
	}
	return result
}

func checkHostCIDROverlap(s exec.Interface, ip string, podPrefixes, servicePrefixes []netip.Prefix) error {
	if len(podPrefixes) == 0 && len(servicePrefixes) == 0 {
		return nil
	}
	out, err := s.Cmd(ip, hostNetworkCIDRsCmd)
	if err != nil {
		return fmt.Errorf("failed to inspect host network routes/addresses on %s: %w", ip, err)
	}
	hostCIDRs := parseHostNetworkCIDRs(string(out))
	for _, hc := range hostCIDRs {
		for _, podCIDR := range podPrefixes {
			if podCIDR.Overlaps(hc.Prefix) {
				return fmt.Errorf(
					"CIDR conflict on host %s: cluster podSubnet (%s) overlaps with host network %s (%s); adjust ClusterConfiguration.networking.podSubnet in Clusterfile (or reconfigure the conflicting host/Docker bridge subnet) and retry",
					ip,
					podCIDR.String(),
					hc.Prefix.String(),
					hc.Source,
				)
			}
		}
		for _, svcCIDR := range servicePrefixes {
			if svcCIDR.Overlaps(hc.Prefix) {
				return fmt.Errorf(
					"CIDR conflict on host %s: cluster serviceSubnet (%s) overlaps with host network %s (%s); adjust ClusterConfiguration.networking.serviceSubnet in Clusterfile (or reconfigure the conflicting host/Docker bridge subnet) and retry",
					ip,
					svcCIDR.String(),
					hc.Prefix.String(),
					hc.Source,
				)
			}
		}
	}
	return nil
}
