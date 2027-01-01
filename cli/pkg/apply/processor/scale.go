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
// - Added mixed-arch scale-up support and multi-arch AppImage backfill/merge.
// - Passed cluster networking/role context to ContainerdChecker in JoinCheck.
// Modified Notice (sealos-k8s, 2027-01-01):
// - Propagate ClusterFile.Process() errors in JoinCheck instead of swallowing them.

package processor

import (
	"context"
	"errors"
	"fmt"
	"sort"

	ociv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/exp/slices"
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
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	fileutil "github.com/labring/sealos/pkg/utils/file"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/maps"
	"github.com/labring/sealos/pkg/utils/rand"
	"github.com/labring/sealos/pkg/utils/yaml"
)

type ScaleProcessor struct {
	maintenanceContext context.Context
	ClusterFile        clusterfile.Interface
	Runtime            runtime.Interface
	Buildah            buildah.Interface
	pullImages         []string
	MastersToJoin      []string
	MastersToDelete    []string
	NodesToJoin        []string
	NodesToDelete      []string
	IsScaleUp          bool
	Guest              guest.Interface
	hostArchs          map[string]string
	needMirrorRegistry bool
	newAppMounts       []v2.MountImage
	detectHostsArchFn  func(cluster *v2.Cluster, hosts []string) (map[string]string, []string, error)
	mirrorRegistryFn   func(cluster *v2.Cluster, mounts []v2.MountImage) error
}

func (c *ScaleProcessor) Execute(cluster *v2.Cluster) error {
	pipLine, err := c.GetPipeLine()
	if err != nil {
		return err
	}

	for _, f := range pipLine {
		if err := checkMaintenanceContext(c.maintenanceContext); err != nil {
			return err
		}
		if err = f(cluster); err != nil {
			return err
		}
	}

	return nil
}

func (c *ScaleProcessor) GetPipeLine() ([]func(cluster *v2.Cluster) error, error) {
	var todoList []func(cluster *v2.Cluster) error
	if c.IsScaleUp {
		todoList = append(todoList,
			c.JoinCheck,
			c.PreProcess,
			c.PreProcessImage,
			c.RunConfig,
			c.MountRootfs,
			c.MirrorRegistry,
			c.Bootstrap,
			// s.GetPhasePluginFunc(plugin.PhasePreJoin),
			c.Join,
			c.RunGuest,
			// s.GetPhasePluginFunc(plugin.PhasePostJoin),
		)
		return todoList, nil
	}

	todoList = append(todoList,
		c.DeleteCheck,
		c.PreProcess,
		c.Delete,
		c.UndoBootstrap,
		// c.ApplyCleanPlugin,
		c.UnMountRootfs,
	)
	return todoList, nil
}

func (c *ScaleProcessor) skipAppMounts(allMount []v2.MountImage) []v2.MountImage {
	mounts := make([]v2.MountImage, 0)
	for _, m := range allMount {
		if !m.IsApplication() {
			mount := m.DeepCopy()
			mounts = append(mounts, *mount)
		}
	}
	return mounts
}

func (c *ScaleProcessor) RunGuest(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline RunGuest in ScaleProcessor.")
	hosts := uniqueHostList(c.MastersToJoin, c.NodesToJoin)
	err := c.Guest.Apply(cluster, c.skipAppMounts(cluster.Status.Mounts), hosts)
	if err != nil {
		return fmt.Errorf("%s: %w", RunGuestFailed, err)
	}
	return nil
}

func (c *ScaleProcessor) Delete(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline Delete in ScaleProcessor.")
	err := c.Runtime.ScaleDown(c.MastersToDelete, c.NodesToDelete)
	if err != nil {
		return err
	}
	if len(c.MastersToDelete) > 0 {
		return c.Runtime.SyncNodeIPVS(
			cluster.GetMasterIPAndPortList(),
			cluster.GetNodeIPAndPortList(),
		)
	}
	return nil
}

func (c *ScaleProcessor) Join(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline Join in ScaleProcessor.")
	err := c.Runtime.ScaleUp(c.MastersToJoin, c.NodesToJoin)
	if err != nil {
		return err
	}
	if len(c.MastersToJoin) > 0 {
		return c.Runtime.SyncNodeIPVS(
			cluster.GetMasterIPAndPortList(),
			cluster.GetNodeIPAndPortList(),
		)
	}
	return c.Runtime.SyncNodeIPVS(cluster.GetMasterIPAndPortList(), c.NodesToJoin)
}

func (c ScaleProcessor) UnMountRootfs(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline UnMountRootfs in ScaleProcessor.")
	hosts := append(c.MastersToDelete, c.NodesToDelete...)
	if cluster.Status.Mounts == nil {
		logger.Warn("delete process unmount rootfs skip is cluster not mount rootfs")
		return nil
	}
	fs, err := rootfs.NewRootfsMounter(cluster.Status.Mounts)
	if err != nil {
		return err
	}
	return fs.UnMountRootfs(c.ClusterFile.GetCluster(), hosts)
}

func (c *ScaleProcessor) JoinCheck(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline JoinCheck in ScaleProcessor.")
	var ips, scales []string
	ips = append(ips, cluster.GetMaster0IPAndPort())
	scales = append(c.MastersToJoin, c.NodesToJoin...)
	ips = append(ips, scales...)
	if c.ClusterFile != nil && c.ClusterFile.GetRuntimeConfig() == nil {
		if err := c.ClusterFile.Process(); err != nil && !errors.Is(err, clusterfile.ErrClusterFileNotExists) {
			return NewCheckError(err)
		}
	}
	opts := buildContainerdCheckerOptions(cluster, c.ClusterFile, nil, c.MastersToJoin)
	return NewCheckError(
		checker.RunCheckList(
			[]checker.Interface{
				checker.NewIPsHostChecker(ips),
				checker.NewContainerdCheckerWithOptions(scales, opts),
			},
			cluster,
			checker.PhasePre,
		),
	)
}

func (c *ScaleProcessor) DeleteCheck(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline DeleteCheck in ScaleProcessor.")
	var ips []string
	ips = append(ips, cluster.GetMaster0IPAndPort())
	// ips = append(ips, c.MastersToDelete...)
	// ips = append(ips, c.NodesToDelete...)
	return NewCheckError(
		checker.RunCheckList(
			[]checker.Interface{checker.NewIPsHostChecker(ips)},
			cluster,
			checker.PhasePre,
		),
	)
}

func (c *ScaleProcessor) PreProcess(cluster *v2.Cluster) error {
	return NewPreProcessError(c.preProcess(cluster))
}

func (c *ScaleProcessor) preProcess(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline PreProcess in ScaleProcessor.")
	err := c.ClusterFile.Process()
	if err != nil {
		return err
	}
	if c.IsScaleUp {
		if err = c.prepareScaleUpMounts(cluster); err != nil {
			return err
		}
		if cluster.GetRootfsImage() == nil || cluster.GetRootfsImage().KubeVersion() == "" {
			return fmt.Errorf("rootfs image not found kube version")
		}
		clusterPath := constants.Clusterfile(cluster.Name)
		obj := []any{cluster}
		if configs := c.ClusterFile.GetConfigs(); len(configs) > 0 {
			for i := range configs {
				obj = append(obj, configs[i])
			}
		}
		if !cluster.IsStandaloneControlPlane() {
			if err = yaml.MarshalFile(clusterPath, obj...); err != nil {
				return err
			}
		}
	}
	if err = SyncClusterStatus(cluster, c.Buildah, false); err != nil {
		return err
	}

	var rt runtime.Interface
	if c.IsScaleUp {
		rt, err = factory.New(cluster, c.ClusterFile.GetRuntimeConfig())
	} else {
		rt, err = factory.New(c.ClusterFile.GetCluster(), c.ClusterFile.GetRuntimeConfig())
	}
	if err != nil {
		return fmt.Errorf("failed to init runtime: %v", err)
	}
	c.Runtime = rt
	setMaintenanceContext(rt, c.maintenanceContext)

	return err
}

func existingMountArchs(mounts []v2.MountImage) ([]string, bool) {
	archSet := make(map[string]struct{})
	hasLegacyEmpty := false
	for i := range mounts {
		if !mounts[i].IsRootFs() && !mounts[i].IsPatch() {
			continue
		}
		if mounts[i].Arch == "" {
			hasLegacyEmpty = true
			continue
		}
		archSet[v2.NormalizeArch(mounts[i].Arch)] = struct{}{}
	}
	archs := make([]string, 0, len(archSet))
	for a := range archSet {
		archs = append(archs, a)
	}
	sort.Strings(archs)
	return archs, hasLegacyEmpty
}

func (c *ScaleProcessor) prepareScaleUpMounts(cluster *v2.Cluster) error {
	joinHosts := uniqueHostList(c.MastersToJoin, c.NodesToJoin)
	existingArchs, hasLegacyEmpty := existingMountArchs(cluster.Status.Mounts)

	probeHosts := append([]string(nil), joinHosts...)
	master0 := cluster.GetMaster0IPAndPort()
	if (hasLegacyEmpty || len(existingArchs) == 0) && master0 != "" {
		probeHosts = uniqueHostList(probeHosts, []string{master0})
	}

	detectFn := c.detectHostsArchFn
	if detectFn == nil {
		detectFn = detectClusterHostsArch
	}
	hostArchs, _, err := detectFn(cluster, probeHosts)
	if err != nil {
		return err
	}
	c.hostArchs = hostArchs

	if (hasLegacyEmpty || len(existingArchs) == 0) && master0 != "" {
		if master0Arch := hostArchs[master0]; master0Arch != "" {
			if hasLegacyEmpty {
				for i := range cluster.Status.Mounts {
					if (cluster.Status.Mounts[i].IsRootFs() || cluster.Status.Mounts[i].IsPatch()) && cluster.Status.Mounts[i].Arch == "" {
						cluster.Status.Mounts[i].Arch = master0Arch
					}
				}
				existingArchs, _ = existingMountArchs(cluster.Status.Mounts)
			}
			if len(existingArchs) == 0 {
				existingArchs = []string{master0Arch}
			}
		}
	}

	joinArchSet := make(map[string]struct{})
	for _, h := range joinHosts {
		if a := hostArchs[h]; a != "" {
			joinArchSet[a] = struct{}{}
		}
	}
	introducedNewArch := false
	var newArchs []string
	targetArchSet := make(map[string]struct{}, len(existingArchs)+len(joinArchSet))
	for _, a := range existingArchs {
		targetArchSet[a] = struct{}{}
	}
	for a := range joinArchSet {
		if !slices.Contains(existingArchs, a) {
			introducedNewArch = true
			newArchs = append(newArchs, a)
		}
		targetArchSet[a] = struct{}{}
	}
	sort.Strings(newArchs)
	targetArchs := make([]string, 0, len(targetArchSet))
	for a := range targetArchSet {
		targetArchs = append(targetArchs, a)
	}
	sort.Strings(targetArchs)

	// cluster status might be overwrite by inappropriate usage, add mounts if loss.
	if err = MountClusterImages(c.Buildah, cluster, true, targetArchs...); err != nil {
		return err
	}
	if len(cluster.Spec.Env) > 0 {
		specEnv := maps.FromSlice(cluster.Spec.Env)
		for i := range cluster.Status.Mounts {
			if !cluster.Status.Mounts[i].IsApplication() {
				cluster.Status.Mounts[i].Env = maps.Merge(cluster.Status.Mounts[i].Env, specEnv)
			}
		}
	}
	c.newAppMounts = nil
	if introducedNewArch {
		if err = c.backfillAppImagesForNewArchs(cluster, existingArchs, newArchs); err != nil {
			return err
		}
	}
	allMountedArchs, _ := existingMountArchs(cluster.Status.Mounts)
	c.needMirrorRegistry = introducedNewArch || len(allMountedArchs) > 1
	return nil
}

func (c *ScaleProcessor) backfillAppImagesForNewArchs(cluster *v2.Cluster, existingArchs, newArchs []string) error {
	var appImages []string
	seenApps := make(map[string]struct{})
	existingAppEnv := make(map[string]map[string]string)
	for i := range cluster.Status.Mounts {
		m := &cluster.Status.Mounts[i]
		if !m.IsApplication() || m.ImageName == "" {
			continue
		}
		// Normalize legacy empty-arch AppImage mounts to the existing cluster arch
		// before adding new architectures so they stay unambiguous.
		if m.Arch == "" && len(existingArchs) == 1 {
			m.Arch = existingArchs[0]
		}
		if _, exists := seenApps[m.ImageName]; !exists {
			seenApps[m.ImageName] = struct{}{}
			appImages = append(appImages, m.ImageName)
			if len(m.Env) > 0 {
				existingAppEnv[m.ImageName] = m.Env
			}
		}
	}
	if len(appImages) == 0 || len(newArchs) == 0 {
		return nil
	}

	resolver, ok := c.Buildah.(buildah.PlatformImageResolver)
	if !ok {
		logger.Warn("buildah client does not support multi-platform resolution; skipping AppImage arch backfill during scale-up")
		return nil
	}

	specEnv := maps.FromSlice(cluster.Spec.Env)
	staged := make([]v2.MountImage, 0, len(appImages)*len(newArchs))
	createdContainers := make([]string, 0, len(appImages)*len(newArchs))
	cleanupCreated := func() {
		for _, name := range createdContainers {
			if name == "" {
				continue
			}
			if delErr := c.Buildah.Delete(name); delErr != nil {
				logger.Warn("failed to cleanup container %s after partial AppImage backfill failure: %v", name, delErr)
			}
		}
	}
	for _, img := range appImages {
		for _, arch := range newArchs {
			if findExplicitArchMountIndex(cluster.Status.Mounts, img, arch) >= 0 {
				continue
			}
			pf := ociv1.Platform{OS: "linux", Architecture: arch}
			pullRef, resErr := resolver.ResolveImageForPlatform(img, pf)
			if resErr != nil {
				logger.Warn("app image %s does not provide platform linux/%s (%v); skipping extra arch mirror during scale-up", img, arch, resErr)
				continue
			}
			platformOpt := buildah.WithPlatformOption(pf)
			if err := c.Buildah.Pull(
				[]string{pullRef},
				buildah.WithPullPolicyOption(buildah.PullIfMissing.String()),
				platformOpt,
			); err != nil {
				cleanupCreated()
				return fmt.Errorf("failed to pull app image %s for linux/%s during scale-up: %w", img, arch, err)
			}
			ctrName := rand.Generator(8)
			bderInfo, err := c.Buildah.Create(ctrName, pullRef, platformOpt)
			if err != nil {
				cleanupCreated()
				return fmt.Errorf("failed to create container for app image %s (linux/%s) during scale-up: %w", img, arch, err)
			}
			createdContainers = append(createdContainers, bderInfo.Container)
			mount := &v2.MountImage{
				Name:       bderInfo.Container,
				ImageName:  img,
				MountPoint: bderInfo.MountPoint,
				Arch:       arch,
			}
			if err = ociToImageMountFromRef(c.Buildah, mount, pullRef); err != nil {
				cleanupCreated()
				return err
			}
			if len(existingAppEnv[img]) > 0 || len(specEnv) > 0 {
				// Preserve user-injected envs from the existing arch mount while keeping
				// the new arch image's own OCI default envs intact, with specEnv taking
				// highest precedence.
				mount.Env = maps.Merge(existingAppEnv[img], mount.Env, specEnv)
			}
			staged = append(staged, *mount)
		}
	}
	for _, m := range staged {
		cluster.Status.Mounts = upsertMountByImageAndArch(cluster.Status.Mounts, m)
		c.newAppMounts = append(c.newAppMounts, m)
	}
	return nil
}

func (c *ScaleProcessor) PreProcessImage(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline PreProcessImage in ScaleProcessor.")

	for i, mount := range cluster.Status.Mounts {
		if mount.IsApplication() {
			continue
		}
		dirs, _ := fileutil.GetAllSubDirs(mount.MountPoint)
		if len(dirs) == 0 {
			createRef := mount.ImageName
			var createOpts []buildah.FlagSetter
			if mount.Arch != "" {
				pf := ociv1.Platform{OS: "linux", Architecture: v2.NormalizeArch(mount.Arch)}
				if resolver, ok := c.Buildah.(buildah.PlatformImageResolver); ok {
					resolved, err := resolver.ResolveImageForPlatform(mount.ImageName, pf)
					if err != nil {
						return err
					}
					createRef = resolved
				}
				createOpts = append(createOpts, buildah.WithPlatformOption(pf))
			}
			clusterManifest, err := c.Buildah.Create(mount.Name, createRef, createOpts...)
			if err != nil {
				return err
			}
			mount.Name = clusterManifest.Container
			mount.MountPoint = clusterManifest.MountPoint
			cluster.Status.Mounts[i] = mount
		}
	}

	return nil
}

func (c *ScaleProcessor) RunConfig(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline RunConfig in ScaleProcessor.")
	eg, _ := errgroup.WithContext(context.Background())
	for _, cManifest := range cluster.Status.Mounts {
		manifest := cManifest
		eg.Go(func() error {
			cfg := config.NewConfiguration(
				manifest.ImageName,
				manifest.MountPoint,
				c.ClusterFile.GetConfigs(),
			)
			return cfg.Dump()
		})
	}
	return eg.Wait()
}

func (c *ScaleProcessor) MountRootfs(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline MountRootfs in ScaleProcessor.")
	hosts := uniqueHostList(c.MastersToJoin, c.NodesToJoin)
	// since app type images are only sent to the first master, in
	// cluster scaling scenario we don't need to sent app images repeatedly.
	// so filter out rootfs/patch type
	mounts, err := sortAndFilterNoneApplicationMounts(cluster)
	if err != nil {
		return err
	}
	fs, err := rootfs.NewRootfsMounterWithArchs(mounts, c.hostArchs)
	if err != nil {
		return err
	}
	return fs.MountRootfs(cluster, hosts)
}

func (c *ScaleProcessor) multiArchAppMounts(allMount []v2.MountImage) []v2.MountImage {
	archsByImage := make(map[string]map[string]struct{})
	for i := range allMount {
		if !allMount[i].IsApplication() || allMount[i].ImageName == "" {
			continue
		}
		if archsByImage[allMount[i].ImageName] == nil {
			archsByImage[allMount[i].ImageName] = make(map[string]struct{})
		}
		archsByImage[allMount[i].ImageName][v2.NormalizeArch(allMount[i].Arch)] = struct{}{}
	}
	mounts := make([]v2.MountImage, 0)
	for _, m := range allMount {
		if m.IsApplication() && len(archsByImage[m.ImageName]) > 1 {
			mounts = append(mounts, *m.DeepCopy())
		}
	}
	return mounts
}

func (c *ScaleProcessor) MirrorRegistry(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline MirrorRegistry in ScaleProcessor.")
	if !c.needMirrorRegistry {
		return nil
	}
	mounts := c.skipAppMounts(cluster.Status.Mounts)
	seen := make(map[string]struct{}, len(mounts))
	mountKey := func(m v2.MountImage) string {
		return m.ImageName + "|" + v2.NormalizeArch(m.Arch) + "|" + m.Name
	}
	for _, m := range mounts {
		seen[mountKey(m)] = struct{}{}
	}
	// Include all persisted multi-arch AppImage mounts in addition to newly
	// backfilled mounts so retrying after a MirrorRegistry failure remains
	// idempotent and never drops previously backfilled AppImage architectures.
	for _, m := range c.multiArchAppMounts(cluster.Status.Mounts) {
		k := mountKey(m)
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			mounts = append(mounts, m)
		}
	}
	for _, m := range c.newAppMounts {
		k := mountKey(m)
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			mounts = append(mounts, *m.DeepCopy())
		}
	}
	if len(mounts) == 0 {
		return nil
	}
	if c.mirrorRegistryFn != nil {
		return c.mirrorRegistryFn(cluster, mounts)
	}
	return MirrorRegistryWithMerge(cluster, mounts)
}

func sortAndFilterNoneApplicationMounts(cluster *v2.Cluster) ([]v2.MountImage, error) {
	ret := make([]v2.MountImage, 0)
	for _, img := range cluster.Spec.Image {
		matched := false
		for _, m := range cluster.Status.Mounts {
			if m.ImageName != img {
				continue
			}
			matched = true
			if !m.IsApplication() {
				ret = append(ret, m)
			}
		}
		if !matched {
			return ret, fmt.Errorf("image %s not mount", img)
		}
	}
	return ret, nil
}

func (c *ScaleProcessor) Bootstrap(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline Bootstrap in ScaleProcessor")
	hosts := uniqueHostList(c.MastersToJoin, c.NodesToJoin)
	bs := bootstrap.New(cluster, c.maintenanceContext)
	return bs.Apply(hosts...)
}

func (c *ScaleProcessor) UndoBootstrap(_ *v2.Cluster) error {
	logger.Info("Executing pipeline UndoBootstrap in ScaleProcessor")
	hosts := uniqueHostList(c.MastersToDelete, c.NodesToDelete)
	bs := bootstrap.New(c.ClusterFile.GetCluster(), c.maintenanceContext)
	return bs.Delete(hosts...)
}

func NewScaleProcessor(
	clusterFile clusterfile.Interface,
	name string,
	images v2.ImageList,
	masterToJoin, masterToDelete, nodeToJoin, nodeToDelete []string,
	contexts ...context.Context,
) (Interface, error) {
	bder, err := buildah.New(name)
	if err != nil {
		return nil, err
	}
	gs, err := guest.NewGuestManager()
	if err != nil {
		return nil, err
	}

	ctx := context.Background()
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	return &ScaleProcessor{
		maintenanceContext: ctx,
		MastersToDelete:    masterToDelete,
		MastersToJoin:      masterToJoin,
		NodesToDelete:      nodeToDelete,
		NodesToJoin:        nodeToJoin,
		ClusterFile:        clusterFile,
		Buildah:            bder,
		pullImages:         images,
		IsScaleUp:          len(masterToJoin) > 0 || len(nodeToJoin) > 0,
		Guest:              gs,
	}, nil
}
