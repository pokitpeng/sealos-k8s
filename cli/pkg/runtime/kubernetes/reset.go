// Copyright © 2022 sealos.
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
// Modified Notice (sealos-k8s, 2026-12-31, updated 2027-01-01):
// - Pass --cri-socket and isolated CRI bin PATH to kubeadm reset so host Docker
//   or system containerd is never touched during sealos reset.
// - Empty /etc/cni/net.d contents without deleting /etc/cni or /etc/cni/net.d
//   directories themselves, preventing host containerd 2.x and isolated
//   sealos-containerd from exiting on CRI CNI conf dir inotify removal errors.

package kubernetes

import (
	"context"
	"fmt"

	"golang.org/x/exp/slices"
	"golang.org/x/sync/errgroup"

	"github.com/labring/sealos/pkg/utils/logger"
)

const (
	removeKubeConfig        = "rm -rf $HOME/.kube"
	remoteCleanMasterOrNode = `if which kubeadm;then kubeadm reset -f %s;fi && ` + cleanKubernetesFiles
	cleanKubernetesFiles    = `rm -rf /etc/kubernetes/ && \
(if [ -d /etc/cni/net.d ]; then find /etc/cni/net.d -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +; fi) && rm -rf /opt/cni && \
rm -rf /var/lib/sealos/control-plane-mode && \
rm -rf %s && (ip link delete kube-ipvs0 >/dev/null 2>&1 || true)
`
)

func (k *KubeadmRuntime) reset() error {
	k.resetNodes(k.getNodeIPAndPortList())
	k.resetMasters(k.getMasterIPAndPortList())
	return nil
}

func (k *KubeadmRuntime) resetNodes(nodes []string) {
	logger.Info("start to reset nodes: %v", nodes)
	eg, _ := errgroup.WithContext(context.Background())
	for _, node := range nodes {
		node := node
		eg.Go(func() error {
			if err := k.resetNode(node, nil); err != nil {
				logger.Error("delete node %s failed %v", node, err)
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return
	}
}

func (k *KubeadmRuntime) resetMasters(nodes []string) {
	logger.Info("start to reset masters: %v", nodes)
	for _, node := range nodes {
		if err := k.resetNode(node, nil); err != nil {
			logger.Error("delete master %s failed %v", node, err)
		}
	}
}

func (k *KubeadmRuntime) buildResetNodeCommand() string {
	kubeadmReset := fmt.Sprintf("kubeadm reset -f%s", vlogToStr(k.klogLevel))
	if k.cluster != nil {
		if criEndpoint := k.cluster.GetCRIEndpoint(); criEndpoint != "" {
			kubeadmReset = fmt.Sprintf("%s --cri-socket %s", kubeadmReset, shellArgument("unix://"+criEndpoint))
		}
	}
	kubeadmReset = k.withCRIBinPath(kubeadmReset)
	return fmt.Sprintf("if which kubeadm;then %s;fi && "+cleanKubernetesFiles, kubeadmReset, k.getEtcdDataDir())
}

func (k *KubeadmRuntime) resetNode(node string, cleanHook func()) error {
	logger.Info("start to reset node: %s", node)
	resetCmd := k.buildResetNodeCommand()

	resetCmdErr := k.sshCmdAsync(node, resetCmd)
	if cleanHook != nil {
		cleanHook()
	}

	if resetCmdErr != nil {
		logger.Error("failed to clean node, exec command %s failed, %v", resetCmd, resetCmdErr)
	}
	removeKubeConfigErr := k.sshCmdAsync(node, removeKubeConfig)
	if removeKubeConfigErr != nil {
		logger.Error("failed to clean node, exec command %s failed, %v", removeKubeConfig, removeKubeConfigErr)
	}
	if slices.Contains(k.cluster.GetNodeIPAndPortList(), node) {
		ipvscleanErr := k.execIPVSClean(node)
		if ipvscleanErr != nil {
			logger.Error("failed to clean node route and ipvs failed, %v", ipvscleanErr)
		}
	}
	return nil
}
