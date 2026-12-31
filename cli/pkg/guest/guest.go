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

package guest

import (
	"context"
	"slices"
	"strings"

	"github.com/labring/sealos/fork/golang/expansion"
	"github.com/labring/sealos/pkg/clusterfile"
	"github.com/labring/sealos/pkg/env"
	"github.com/labring/sealos/pkg/exec"
	"github.com/labring/sealos/pkg/ssh"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/maps"
	stringsutil "github.com/labring/sealos/pkg/utils/strings"
	"golang.org/x/sync/errgroup"
)

type Interface interface {
	Apply(cluster *v2.Cluster, mounts []v2.MountImage, targetHosts []string) error
	Delete(cluster *v2.Cluster) error
}

type Default struct {
	execerFactory func(cluster *v2.Cluster) (exec.Interface, error)
}

func NewGuestManager() (Interface, error) {
	return &Default{}, nil
}

func (d *Default) getExecer(cluster *v2.Cluster) (exec.Interface, error) {
	if d != nil && d.execerFactory != nil {
		return d.execerFactory(cluster)
	}
	sshClient := ssh.NewCacheClientFromCluster(cluster, true)
	return exec.New(sshClient)
}

func mountsNeedArchFilter(mounts []v2.MountImage) bool {
	for i := range mounts {
		if (mounts[i].IsRootFs() || mounts[i].IsPatch()) && mounts[i].Arch != "" {
			return true
		}
	}
	return false
}

func hasDuplicateAppImage(mounts []v2.MountImage) bool {
	seen := make(map[string]struct{})
	for i := range mounts {
		if !mounts[i].IsApplication() || mounts[i].ImageName == "" {
			continue
		}
		if _, ok := seen[mounts[i].ImageName]; ok {
			return true
		}
		seen[mounts[i].ImageName] = struct{}{}
	}
	return false
}

func (d *Default) Apply(cluster *v2.Cluster, mounts []v2.MountImage, targetHosts []string) error {
	envGetter := env.NewEnvProcessor(cluster)
	execer, err := d.getExecer(cluster)
	if err != nil {
		return err
	}

	var hostArchMap map[string]string
	if mountsNeedArchFilter(mounts) && len(targetHosts) > 0 {
		hostArchMap, _, err = exec.DetectHostsArch(execer, targetHosts)
		if err != nil {
			return err
		}
	}

	master0 := cluster.GetMaster0IPAndPort()
	if hasDuplicateAppImage(mounts) && master0 != "" && hostArchMap[master0] == "" {
		masterArchMap, _, err := exec.DetectHostsArch(execer, []string{master0})
		if err != nil {
			return err
		}
		if hostArchMap == nil {
			hostArchMap = make(map[string]string, 1)
		}
		for h, a := range masterArchMap {
			hostArchMap[h] = a
		}
	}

	selectedAppIdx := v2.SelectAppMountIndicesForArch(mounts, hostArchMap[master0])

	for i, m := range mounts {
		logicalIdx := i
		if i > 0 && len(mounts) > 0 && mounts[0].ImageName != "" && m.ImageName == mounts[0].ImageName {
			logicalIdx = 0
		}
		switch {
		case m.IsRootFs(), m.IsPatch():
			eg, ctx := errgroup.WithContext(context.Background())
			for j := range targetHosts {
				node := targetHosts[j]
				if m.Arch != "" {
					if hostArch, ok := hostArchMap[node]; ok && !m.MatchesArch(hostArch) {
						continue
					}
				}
				// Standalone control-plane binaries and services are managed
				// by the dedicated lifecycle, so the rootfs image hooks never
				// run on those hosts. Patch images are the supported way to
				// layer host-level changes and still execute everywhere; the
				// patch scripts themselves decide what to do per host.
				if m.IsRootFs() && cluster.IsStandaloneControlPlane() &&
					isControlPlaneHost(cluster, node) {
					continue
				}
				envs := withMaintenanceInherit(cluster, maps.Merge(m.Env, envGetter.Getenv(node)))
				cmds := formalizeImageCommands(cluster, logicalIdx, m, envs)
				eg.Go(func() error {
					return execer.CmdAsyncWithContext(ctx, node,
						stringsutil.RenderShellWithEnv(strings.Join(cmds, "; "), envs),
					)
				})
			}
			if err := eg.Wait(); err != nil {
				return err
			}
		case m.IsApplication():
			if !selectedAppIdx[i] {
				continue
			}
			// only run on the first master
			envs := withMaintenanceInherit(
				cluster, maps.Merge(m.Env, envGetter.Getenv(cluster.GetMaster0IP())),
			)
			cmds := formalizeImageCommands(cluster, logicalIdx, m, envs)
			if err := execer.CmdAsync(cluster.GetMaster0IPAndPort(),
				stringsutil.RenderShellWithEnv(strings.Join(cmds, "; "), envs),
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func isControlPlaneHost(cluster *v2.Cluster, host string) bool {
	if slices.Contains(cluster.GetMasterIPAndPortList(), host) {
		return true
	}
	return slices.Contains(cluster.GetMasterIPList(), host)
}

// withMaintenanceInherit marks every guest command with the cluster whose
// maintenance lock the driving lifecycle command holds, so cluster images that
// invoke a nested sealos inherit its serialization instead of failing on the
// lock.
func withMaintenanceInherit(cluster *v2.Cluster, envs map[string]string) map[string]string {
	if envs == nil {
		envs = make(map[string]string, 1)
	}
	envs[clusterfile.MaintenanceInheritEnvKey] = cluster.Name
	return envs
}

func formalizeImageCommands(
	cluster *v2.Cluster,
	index int,
	m v2.MountImage,
	extraEnvs map[string]string,
) []string {
	envs := maps.Merge(m.Env, extraEnvs)
	envs = v2.MergeEnvWithBuiltinKeys(envs, m)
	mapping := expansion.MappingFuncFor(envs)

	cmds := make([]string, 0)
	for i := range m.Entrypoint {
		cmds = append(
			cmds,
			FormalizeWorkingCommand(
				cluster.Name,
				m.Name,
				m.Type,
				expansion.Expand(m.Entrypoint[i], mapping),
			),
		)
	}
	if index == 0 && len(cluster.Spec.Command) > 0 {
		for i := range cluster.Spec.Command {
			cmds = append(
				cmds,
				FormalizeWorkingCommand(
					cluster.Name,
					m.Name,
					m.Type,
					expansion.Expand(cluster.Spec.Command[i], mapping),
				),
			)
		}
	} else {
		for i := range m.Cmd {
			cmds = append(
				cmds,
				FormalizeWorkingCommand(
					cluster.Name,
					m.Name,
					m.Type,
					expansion.Expand(m.Cmd[i], mapping),
				),
			)
		}
	}

	return cmds
}

func (d Default) Delete(_ *v2.Cluster) error {
	panic("not yet implemented")
}
