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
// - Added mixed-arch node detection and multi-arch AppImage/rootfs handling.
// - Passed cluster networking/registry context to ContainerdChecker for
//   isolated runtime preflight conflict and CIDR overlap checks.
// Modified Notice (sealos-k8s, 2027-01-01):
// - Enforced extraEnvs > cluster.Spec.Env > mounted rootfs precedence for
//   SEALOS_SYS_CRI_ENDPOINT and registryPort in buildContainerdCheckerOptions.

package processor

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/labring/sealos/pkg/bootstrap"
	"github.com/labring/sealos/pkg/buildah"
	"github.com/labring/sealos/pkg/checker"
	"github.com/labring/sealos/pkg/clusterfile"
	"github.com/labring/sealos/pkg/config"
	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/filesystem/rootfs"
	"github.com/labring/sealos/pkg/guest"
	"github.com/labring/sealos/pkg/runtime"
	"github.com/labring/sealos/pkg/runtime/factory"
	kubetypes "github.com/labring/sealos/pkg/runtime/kubernetes/types"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/maps"
	"github.com/labring/sealos/pkg/utils/yaml"
)

type CreateProcessor struct {
	maintenanceContext context.Context
	ClusterFile        clusterfile.Interface
	Buildah            buildah.Interface
	Runtime            runtime.Interface
	Guest              guest.Interface
	ExtraEnvs          map[string]string // parsing from CLI arguments
	hostArchs          map[string]string
	detectHostsArchFn  func(cluster *v2.Cluster, hosts []string) (map[string]string, []string, error)
}

func (c *CreateProcessor) Execute(cluster *v2.Cluster) error {
	pipeLine, err := c.GetPipeLine()
	if err != nil {
		return err
	}
	for _, f := range pipeLine {
		if err := checkMaintenanceContext(c.maintenanceContext); err != nil {
			return err
		}
		if err = f(cluster); err != nil {
			return err
		}
	}

	return nil
}

func (c *CreateProcessor) GetPipeLine() ([]func(cluster *v2.Cluster) error, error) {
	var todoList []func(cluster *v2.Cluster) error
	todoList = append(todoList,
		// c.GetPhasePluginFunc(plugin.PhaseOriginally),
		c.Check,
		c.PreProcess,
		c.RunConfig,
		c.MountRootfs,
		c.MirrorRegistry,
		c.Bootstrap,
		// c.GetPhasePluginFunc(plugin.PhasePreInit),
		c.Init,
		c.Join,
		// c.GetPhasePluginFunc(plugin.PhasePreGuest),
		c.RunGuest,
		// c.GetPhasePluginFunc(plugin.PhasePostInstall),
	)

	return todoList, nil
}

// buildContainerdCheckerOptions gathers preflight options using the highest-priority
// override sources available prior to PreProcess:
//   1. CLI --env overrides (extraEnvs)
//   2. Cluster.Spec.Env
//   3. Mounted rootfs image env (cluster.GetCRIEndpoint() / rootfs.Env["registryPort"])
//
// Boundary note: CreateProcessor.Check runs before CreateProcessor.PreProcess mounts
// rootfs images, so cluster.Status.Mounts is typically empty during initial cluster
// creation. Any non-default SEALOS_SYS_CRI_ENDPOINT or registryPort defined solely
// inside a rootfs image's OCI ENV (without --env or Cluster.Spec.Env) becomes
// visible only after PreProcess mounts the image; those post-mount values are also
// enforced on-node by rootfs/containerd/scripts/check.sh during Bootstrap.
func buildContainerdCheckerOptions(
	cluster *v2.Cluster,
	cf clusterfile.Interface,
	extraEnvs map[string]string,
	extraMasters []string,
) checker.ContainerdCheckerOptions {
	opts := checker.ContainerdCheckerOptions{
		MasterIPs:   uniqueHostList(cluster.GetMasterIPAndPortList(), extraMasters),
		RegistryIPs: cluster.GetRegistryIPAndPortList(),
	}
	var specEnv map[string]string
	if cluster != nil && len(cluster.Spec.Env) > 0 {
		specEnv = maps.FromSlice(cluster.Spec.Env)
	}

	if ep := strings.TrimSpace(extraEnvs[v2.ImageCRIEndpointSysKey]); ep != "" {
		opts.CRIEndpoint = strings.TrimPrefix(ep, "unix://")
	} else if ep := strings.TrimSpace(specEnv[v2.ImageCRIEndpointSysKey]); ep != "" {
		opts.CRIEndpoint = strings.TrimPrefix(ep, "unix://")
	} else if cluster != nil {
		opts.CRIEndpoint = cluster.GetCRIEndpoint()
	}

	if port := strings.TrimSpace(extraEnvs["registryPort"]); port != "" {
		opts.RegistryPort = port
	} else if port := strings.TrimSpace(specEnv["registryPort"]); port != "" {
		opts.RegistryPort = port
	} else if cluster != nil {
		if root := cluster.GetRootfsImage(); root != nil {
			if port := strings.TrimSpace(root.Env["registryPort"]); port != "" {
				opts.RegistryPort = port
			}
		}
	}

	if cf != nil {
		if rtCfg, ok := cf.GetRuntimeConfig().(*kubetypes.KubeadmConfig); ok && rtCfg != nil {
			opts.PodSubnet = rtCfg.ClusterConfiguration.Networking.PodSubnet
			opts.ServiceSubnet = rtCfg.ClusterConfiguration.Networking.ServiceSubnet
		}
	}
	return opts
}

func (c *CreateProcessor) Check(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline Check in CreateProcessor.")
	var ips []string
	// the order doesn't matter
	ips = append(ips, cluster.GetMasterIPAndPortList()...)
	ips = append(ips, cluster.GetNodeIPAndPortList()...)
	opts := buildContainerdCheckerOptions(cluster, c.ClusterFile, c.ExtraEnvs, nil)
	return NewCheckError(checker.RunCheckList([]checker.Interface{checker.NewIPsHostChecker(ips), checker.NewContainerdCheckerWithOptions(ips, opts)}, cluster, checker.PhasePre))
}

func (c *CreateProcessor) PreProcess(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline PreProcess in CreateProcessor.")
	return NewPreProcessError(c.preProcess(cluster))
}

func (c *CreateProcessor) preProcess(cluster *v2.Cluster) error {
	hosts := uniqueHostList(
		cluster.GetMasterIPAndPortList(),
		cluster.GetNodeIPAndPortList(),
		cluster.GetRegistryIPAndPortList(),
	)
	detectFn := c.detectHostsArchFn
	if detectFn == nil {
		detectFn = detectClusterHostsArch
	}
	hostArchs, archs, err := detectFn(cluster, hosts)
	if err != nil {
		return err
	}
	c.hostArchs = hostArchs

	if err := MountClusterImages(c.Buildah, cluster, false, archs...); err != nil {
		return err
	}
	// env in cluster.spec will be merged into every mounts object
	env := maps.FromSlice(cluster.Spec.Env)
	// extra env must been set at the very first
	for i := range cluster.Status.Mounts {
		cluster.Status.Mounts[i].Env = maps.Merge(cluster.Status.Mounts[i].Env, env, c.ExtraEnvs)
	}

	rt, err := factory.New(cluster, c.ClusterFile.GetRuntimeConfig())
	if err != nil {
		return fmt.Errorf("failed to init runtime, %v", err)
	}
	c.Runtime = rt
	setMaintenanceContext(rt, c.maintenanceContext)
	return nil
}

func (c *CreateProcessor) RunConfig(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline RunConfig in CreateProcessor.")
	eg, _ := errgroup.WithContext(context.Background())
	for _, cManifest := range cluster.Status.Mounts {
		manifest := cManifest
		eg.Go(func() error {
			cfg := config.NewConfiguration(manifest.ImageName, manifest.MountPoint, c.ClusterFile.GetConfigs())
			return cfg.Dump()
		})
	}
	return eg.Wait()
}

func (c *CreateProcessor) MountRootfs(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline MountRootfs in CreateProcessor.")
	hosts := append(append([]string(nil), cluster.GetMasterIPAndPortList()...), cluster.GetNodeIPAndPortList()...)
	fs, err := rootfs.NewRootfsMounterWithArchs(cluster.Status.Mounts, c.hostArchs)
	if err != nil {
		return err
	}
	return fs.MountRootfs(cluster, hosts)
}

func (c *CreateProcessor) MirrorRegistry(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline MirrorRegistry in CreateProcessor.")
	if hasMultiArchMounts(cluster.Status.Mounts) {
		return MirrorRegistryWithMerge(cluster, cluster.Status.Mounts)
	}
	return MirrorRegistry(cluster, cluster.Status.Mounts)
}

func (c *CreateProcessor) Bootstrap(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline Bootstrap in CreateProcessor")
	hosts := append(cluster.GetMasterIPAndPortList(), cluster.GetNodeIPAndPortList()...)
	bs := bootstrap.New(cluster, c.maintenanceContext)
	return bs.Apply(hosts...)
}

func (c *CreateProcessor) Init(_ *v2.Cluster) error {
	logger.Info("Executing pipeline Init in CreateProcessor.")
	// move init runtime here?
	return c.Runtime.Init()
}

func (c *CreateProcessor) Join(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline Join in CreateProcessor.")
	err := c.Runtime.ScaleUp(cluster.GetMasterIPAndPortList()[1:], cluster.GetNodeIPAndPortList())
	if err != nil {
		return err
	}
	err = c.Runtime.SyncNodeIPVS(cluster.GetMasterIPAndPortList(), cluster.GetNodeIPAndPortList())
	if err != nil {
		return err
	}
	return yaml.MarshalFile(constants.Clusterfile(cluster.Name), cluster)
}

func (c *CreateProcessor) RunGuest(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline RunGuest in CreateProcessor.")
	err := c.Guest.Apply(cluster, cluster.Status.Mounts, cluster.GetAllIPS())
	if err != nil {
		return fmt.Errorf("%s: %w", RunGuestFailed, err)
	}
	return nil
}

func NewCreateProcessor(ctx context.Context, name string, clusterFile clusterfile.Interface) (Interface, error) {
	bder, err := buildah.New(name)
	if err != nil {
		return nil, err
	}
	gs, err := guest.NewGuestManager()
	if err != nil {
		return nil, err
	}

	return &CreateProcessor{
		maintenanceContext: ctx,
		ClusterFile:        clusterFile,
		Buildah:            bder,
		Guest:              gs,
		ExtraEnvs:          GetEnvs(ctx),
	}, nil
}
