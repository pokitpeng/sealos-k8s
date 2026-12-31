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

package processor

import (
	"context"
	"fmt"
	goruntime "runtime"
	"sort"
	"strings"

	ociv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/labring/sealos/pkg/buildah"
	"github.com/labring/sealos/pkg/clusterfile"
	"github.com/labring/sealos/pkg/config"
	"github.com/labring/sealos/pkg/filesystem/rootfs"
	"github.com/labring/sealos/pkg/guest"
	"github.com/labring/sealos/pkg/runtime"
	"github.com/labring/sealos/pkg/runtime/factory"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/confirm"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/maps"
	"github.com/labring/sealos/pkg/utils/rand"
	stringsutil "github.com/labring/sealos/pkg/utils/strings"
)

var ForceOverride bool

type InstallProcessor struct {
	maintenanceContext context.Context
	ClusterFile        clusterfile.Interface
	Buildah            buildah.Interface
	Runtime            runtime.Interface
	Guest              guest.Interface
	NewMounts          []v2.MountImage
	NewImages          []string
	ExtraEnvs          map[string]string // parsing from CLI arguments
	imagesToOverride   []string
	clusterArchs       []string
	hostArchs          map[string]string
	detectHostsArchFn  func(cluster *v2.Cluster, hosts []string) (map[string]string, []string, error)
	mirrorRegistryFn   func(cluster *v2.Cluster, mounts []v2.MountImage, useMerge bool) error
}

func (c *InstallProcessor) Execute(cluster *v2.Cluster) error {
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

func (c *InstallProcessor) GetPipeLine() ([]func(cluster *v2.Cluster) error, error) {
	var todoList []func(cluster *v2.Cluster) error
	todoList = append(todoList,
		c.SyncStatusAndCheck,
		c.ConfirmOverrideApps,
		c.PreProcess,
		c.RunConfig,
		c.MountRootfs,
		c.MirrorRegistry,
		c.UpgradeIfNeed,
		// i.GetPhasePluginFunc(plugin.PhasePreGuest),
		c.RunGuest,
		c.PostProcess,
		// i.GetPhasePluginFunc(plugin.PhasePostInstall),
	)
	return todoList, nil
}

func (c *InstallProcessor) SyncStatusAndCheck(_ *v2.Cluster) error {
	logger.Info("Executing SyncStatusAndCheck Pipeline in InstallProcessor")
	err := c.ClusterFile.Process()
	if err != nil {
		return err
	}
	current := c.ClusterFile.GetCluster()
	if err = SyncClusterStatus(current, c.Buildah, false); err != nil {
		return err
	}
	imageList := sets.NewString(current.Spec.Image...)
	for _, img := range c.NewImages {
		if imageList.Has(img) {
			c.imagesToOverride = append(c.imagesToOverride, img)
		}
	}
	return nil
}

func (c *InstallProcessor) ConfirmOverrideApps(_ *v2.Cluster) error {
	logger.Info("Executing ConfirmOverrideApps Pipeline in InstallProcessor")

	if ForceOverride || len(c.imagesToOverride) == 0 {
		return nil
	}

	prompt := fmt.Sprintf("are you sure to override these following apps? \n%s\t", strings.Join(c.imagesToOverride, "\n"))
	cancelledMsg := "you have canceled to override these apps"
	pass, err := confirm.Confirm(prompt, cancelledMsg)
	if err != nil {
		return err
	}
	if !pass {
		// return a cancelled error to stop apply process.
		return ErrCancelled
	}
	ForceOverride = true
	return nil
}

func (c *InstallProcessor) resolveClusterArchs(cluster *v2.Cluster) []string {
	existingArchs, _ := existingMountArchs(cluster.Status.Mounts)
	if len(existingArchs) > 1 {
		return existingArchs
	}

	hosts := uniqueHostList(
		cluster.GetMasterIPAndPortList(),
		cluster.GetNodeIPAndPortList(),
	)
	if len(hosts) > 0 {
		detectFn := c.detectHostsArchFn
		if detectFn == nil {
			detectFn = detectClusterHostsArch
		}
		hostArchs, detectedArchs, err := detectFn(cluster, hosts)
		if err == nil && len(detectedArchs) > 0 {
			c.hostArchs = hostArchs
			merged := make(map[string]struct{}, len(existingArchs)+len(detectedArchs))
			for _, a := range existingArchs {
				merged[a] = struct{}{}
			}
			for _, a := range detectedArchs {
				merged[a] = struct{}{}
			}
			archs := make([]string, 0, len(merged))
			for a := range merged {
				archs = append(archs, a)
			}
			sort.Strings(archs)
			return archs
		}
		if err != nil {
			logger.Warn("failed to probe cluster node architectures (%v); falling back to mounted rootfs architectures", err)
		}
	}

	if len(existingArchs) > 0 {
		return existingArchs
	}
	return []string{goruntime.GOARCH}
}

func (c *InstallProcessor) PreProcess(cluster *v2.Cluster) error {
	logger.Info("Executing PreProcess Pipeline in InstallProcessor")
	clusterArchs := c.resolveClusterArchs(cluster)
	c.clusterArchs = clusterArchs

	imageTypes := sets.NewString()
	imageTypeByName := make(map[string]string, len(c.NewImages))
	for _, image := range c.NewImages {
		oci, err := inspectImageForArchs(c.Buildah, image, clusterArchs)
		if err != nil && len(clusterArchs) == 1 && clusterArchs[0] == goruntime.GOARCH {
			if pullErr := c.Buildah.Pull([]string{image}, buildah.WithPullPolicyOption(buildah.PullIfMissing.String())); pullErr == nil {
				oci, err = inspectImageForArchs(c.Buildah, image, clusterArchs)
			}
		}
		if err != nil {
			return err
		}
		imgType := string(v2.AppImage)
		if oci.OCIv1 != nil && oci.OCIv1.Config.Labels != nil {
			if t := maps.GetFromKeys(oci.OCIv1.Config.Labels, v2.ImageTypeKeys...); t != "" {
				imgType = t
			}
		}
		imageTypes.Insert(imgType)
		imageTypeByName[image] = imgType
	}

	if len(clusterArchs) > 1 && (imageTypes.Has(string(v2.RootfsImage)) || imageTypes.Has(string(v2.PatchImage))) {
		return fmt.Errorf("installing RootfsImage or PatchImage on a mixed-architecture cluster (architectures: %s) is not supported yet; only AppImage installation is supported on mixed-arch clusters", strings.Join(clusterArchs, ", "))
	}

	// This code ensures that `mount` always contains the latest `MountImage` instances from `cluster.Status.Mounts`
	// and that each `(ImageName, Arch)` pair is represented by only one corresponding instance in `mounts`.
	type mountKey struct {
		imageName string
		arch      string
	}
	mountIndexes := make(map[mountKey]int)
	for i := range cluster.Status.Mounts {
		key := mountKey{
			imageName: cluster.Status.Mounts[i].ImageName,
			arch:      v2.NormalizeArch(cluster.Status.Mounts[i].Arch),
		}
		mountIndexes[key] = i
	}

	indexes := make([]int, 0)
	for i := range mountIndexes {
		indexes = append(indexes, mountIndexes[i])
	}
	sort.Ints(indexes)
	mounts := make([]v2.MountImage, 0)
	for _, index := range indexes {
		mounts = append(mounts, cluster.Status.Mounts[index])
	}
	cluster.Status.Mounts = mounts

	for _, img := range c.NewImages {
		existingMounts := findMountsByImageName(cluster.Status.Mounts, img)
		if len(existingMounts) > 0 {
			if !ForceOverride {
				continue
			}
			logger.Debug("trying to override app %s (%d existing mounts)", img, len(existingMounts))
			for _, oldMount := range existingMounts {
				if oldMount.Name != "" {
					if err := c.Buildah.Delete(oldMount.Name); err != nil {
						return err
					}
				}
			}
			cluster.Status.Mounts = removeMountsByImageName(cluster.Status.Mounts, img)
		}

		imgType := imageTypeByName[img]
		isApp := imgType == "" || imgType == string(v2.AppImage)
		if isApp {
			newMounts, err := mountAppImageForArchs(c.Buildah, cluster, img, clusterArchs, false, c.ExtraEnvs)
			if err != nil {
				return err
			}
			cluster.Spec.Image = stringsutil.Merge(cluster.Spec.Image, img)
			c.NewMounts = append(c.NewMounts, newMounts...)
			continue
		}
		cluster.Spec.Image = stringsutil.Merge(cluster.Spec.Image, img)

		pullRef := img
		pullOpts := []buildah.FlagSetter{buildah.WithPullPolicyOption(buildah.PullIfMissing.String())}
		var createOpts []buildah.FlagSetter
		targetArch := ""
		if len(clusterArchs) > 0 {
			targetArch = clusterArchs[0]
		}
		if targetArch != "" && targetArch != goruntime.GOARCH {
			pf := ociv1.Platform{OS: "linux", Architecture: targetArch}
			if resolver, ok := c.Buildah.(buildah.PlatformImageResolver); ok {
				resolved, resErr := resolver.ResolveImageForPlatform(img, pf)
				if resErr != nil {
					return fmt.Errorf("failed to resolve image %s for linux/%s: %w", img, targetArch, resErr)
				}
				pullRef = resolved
			}
			platformOpt := buildah.WithPlatformOption(pf)
			pullOpts = append(pullOpts, platformOpt)
			createOpts = append(createOpts, platformOpt)
		}

		if err := c.Buildah.Pull([]string{pullRef}, pullOpts...); err != nil {
			return err
		}
		ctrName := rand.Generator(8)
		bderInfo, err := c.Buildah.Create(ctrName, pullRef, createOpts...)
		if err != nil {
			return err
		}
		mount := &v2.MountImage{
			Name:       bderInfo.Container,
			MountPoint: bderInfo.MountPoint,
			ImageName:  img,
		}
		if targetArch != "" && targetArch != goruntime.GOARCH {
			mount.Arch = targetArch
		}
		if err = ociToImageMountFromRef(c.Buildah, mount, pullRef); err != nil {
			return err
		}
		mount.Env = maps.Merge(mount.Env, c.ExtraEnvs)
		cluster.Status.Mounts = upsertMountByImageAndArch(cluster.Status.Mounts, *mount)
		c.NewMounts = append(c.NewMounts, *mount)
	}

	rt, err := factory.New(cluster, c.ClusterFile.GetRuntimeConfig())
	if err != nil {
		return fmt.Errorf("failed to init runtime, %v", err)
	}
	c.Runtime = rt
	setMaintenanceContext(rt, c.maintenanceContext)
	return nil
}

func (c *InstallProcessor) UpgradeIfNeed(cluster *v2.Cluster) error {
	logger.Info("Executing UpgradeIfNeed Pipeline in InstallProcessor")
	upgradedVersions := sets.NewString()
	for _, img := range c.NewMounts {
		version := img.KubeVersion()
		if version == "" || upgradedVersions.Has(version) {
			continue
		}
		err := c.Runtime.Upgrade(version)
		if err != nil {
			logger.Error("upgrade cluster failed")
			return err
		}
		upgradedVersions.Insert(version)
		//upgrade success; replace the old cluster mount
		cluster.ReplaceRootfsImage()
	}
	return nil
}

func (c *InstallProcessor) PostProcess(*v2.Cluster) error {
	if len(c.NewMounts) == 0 {
		logger.Info("no apps has been changed")
	} else {
		logger.Info("succeeded install app in this cluster")
	}
	return nil
}

func (c *InstallProcessor) RunConfig(_ *v2.Cluster) error {
	if len(c.NewMounts) == 0 {
		return nil
	}
	eg, _ := errgroup.WithContext(context.Background())
	for _, cManifest := range c.NewMounts {
		manifest := cManifest
		eg.Go(func() error {
			cfg := config.NewConfiguration(manifest.ImageName, manifest.MountPoint, c.ClusterFile.GetConfigs())
			return cfg.Dump()
		})
	}
	return eg.Wait()
}

func (c *InstallProcessor) MountRootfs(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline MountRootfs in InstallProcessor.")
	if len(c.NewMounts) == 0 {
		return nil
	}
	hosts := uniqueHostList(cluster.GetMasterIPAndPortList(), cluster.GetNodeIPAndPortList())
	fs, err := rootfs.NewRootfsMounterWithArchs(c.NewMounts, c.hostArchs)
	if err != nil {
		return err
	}
	return fs.MountRootfs(cluster, hosts)
}

func (c *InstallProcessor) MirrorRegistry(cluster *v2.Cluster) error {
	logger.Info("Executing pipeline MirrorRegistry in InstallProcessor.")
	if len(c.NewMounts) == 0 {
		return nil
	}
	existingArchs, _ := existingMountArchs(cluster.Status.Mounts)
	useMerge := len(c.clusterArchs) > 1 || len(existingArchs) > 1 || hasMultiArchMounts(c.NewMounts)
	if c.mirrorRegistryFn != nil {
		return c.mirrorRegistryFn(cluster, c.NewMounts, useMerge)
	}
	if useMerge {
		return MirrorRegistryWithMerge(cluster, c.NewMounts)
	}
	return MirrorRegistry(cluster, c.NewMounts)
}

func (c *InstallProcessor) RunGuest(cluster *v2.Cluster) error {
	if len(c.NewMounts) == 0 {
		return nil
	}
	return c.Guest.Apply(cluster, c.NewMounts, cluster.GetAllIPS())
}

func NewInstallProcessor(ctx context.Context, clusterFile clusterfile.Interface, images []string) (Interface, error) {
	bder, err := buildah.New(clusterFile.GetCluster().Name)
	if err != nil {
		return nil, err
	}

	gs, err := guest.NewGuestManager()
	if err != nil {
		return nil, err
	}

	return &InstallProcessor{
		maintenanceContext: ctx,
		ClusterFile:        clusterFile,
		Buildah:            bder,
		Guest:              gs,
		NewImages:          images,
		ExtraEnvs:          GetEnvs(ctx),
	}, nil
}
