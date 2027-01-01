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
// Modified Notice (sealos-k8s, 2027-01-01):
// - Enabled mixed-arch RootfsImage upgrades (keeping PatchImage blocked on
//   mixed-arch clusters) with pre-pull semver validation, fail-closed node
//   architecture probing, per-arch digest mounting with top-level PreProcess
//   rollback (including Spec.Image restoration), allowlisted env preservation,
//   and best-effort cleanup of replaced rootfs containers.

package processor

import (
	"context"
	"fmt"
	goruntime "runtime"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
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
		cluster.GetRegistryIPAndPortList(),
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

func validateKubeUpgradeVersion(currVersion, targetVersion string) error {
	v0, err := semver.NewVersion(currVersion)
	if err != nil {
		return fmt.Errorf("invalid current kubernetes version %q: %w", currVersion, err)
	}
	v1, err := semver.NewVersion(targetVersion)
	if err != nil {
		return fmt.Errorf("invalid target kubernetes version %q: %w", targetVersion, err)
	}
	if v0.Equal(v1) {
		return nil
	}
	if v0.Major() != v1.Major() {
		return fmt.Errorf("cannot upgrade across major versions, %s -> %s", currVersion, targetVersion)
	}
	if v0.GreaterThan(v1) {
		return fmt.Errorf("cannot apply an older version %s than %s", targetVersion, currVersion)
	}
	if v0.Minor()+1 < v1.Minor() {
		return fmt.Errorf("cannot be upgraded across more than one minor release, %s -> %s", currVersion, targetVersion)
	}
	return nil
}

func (c *InstallProcessor) ensureHostArchsForRootfsUpgrade(cluster *v2.Cluster, clusterArchs []string) ([]string, error) {
	hosts := uniqueHostList(
		cluster.GetMasterIPAndPortList(),
		cluster.GetNodeIPAndPortList(),
		cluster.GetRegistryIPAndPortList(),
	)
	if len(hosts) == 0 {
		return clusterArchs, nil
	}

	allCovered := len(c.hostArchs) >= len(hosts)
	if allCovered {
		for _, h := range hosts {
			if strings.TrimSpace(c.hostArchs[h]) == "" {
				allCovered = false
				break
			}
		}
	}
	if allCovered {
		merged := make(map[string]struct{}, len(clusterArchs)+len(c.hostArchs))
		for _, a := range clusterArchs {
			if norm := v2.NormalizeArch(a); norm != "" {
				merged[norm] = struct{}{}
			}
		}
		for _, h := range hosts {
			if norm := v2.NormalizeArch(c.hostArchs[h]); norm != "" {
				merged[norm] = struct{}{}
			}
		}
		archs := make([]string, 0, len(merged))
		for a := range merged {
			archs = append(archs, a)
		}
		sort.Strings(archs)
		c.clusterArchs = archs
		return archs, nil
	}

	detectFn := c.detectHostsArchFn
	if detectFn == nil {
		detectFn = detectClusterHostsArch
	}
	hostArchs, detectedArchs, err := detectFn(cluster, hosts)
	if err != nil {
		return nil, fmt.Errorf("failed to detect cluster node architectures for RootfsImage upgrade: %w", err)
	}
	for _, h := range hosts {
		if strings.TrimSpace(hostArchs[h]) == "" {
			return nil, fmt.Errorf("failed to detect architecture for host %s during RootfsImage upgrade", h)
		}
	}
	c.hostArchs = hostArchs

	merged := make(map[string]struct{}, len(clusterArchs)+len(detectedArchs))
	for _, a := range clusterArchs {
		if norm := v2.NormalizeArch(a); norm != "" {
			merged[norm] = struct{}{}
		}
	}
	for _, a := range detectedArchs {
		if norm := v2.NormalizeArch(a); norm != "" {
			merged[norm] = struct{}{}
		}
	}
	archs := make([]string, 0, len(merged))
	for a := range merged {
		archs = append(archs, a)
	}
	sort.Strings(archs)
	c.clusterArchs = archs
	return archs, nil
}

// rootfsUpgradePreservedEnvKeys defines the explicit allowlist of cluster
// instance-level environment keys inherited from the previous RootfsImage
// during an upgrade. Image-level defaults (such as sandboxImage,
// SEALOS_SYS_KUBE_VERSION, SEALOS_SYS_IMAGE_ENDPOINT, etc.) always come from
// the target RootfsImage unless explicitly overridden in Cluster.Spec.Env or
// CLI ExtraEnvs.
var rootfsUpgradePreservedEnvKeys = map[string]struct{}{
	v2.ImageCRIEndpointSysKey: {},
	v2.ImageCRIConfigSysKey:   {},
	v2.ImageCRIBinDirSysKey:   {},
	"criData":                 {},
	"registryData":            {},
	"registryConfig":          {},
	"registryDomain":          {},
	"registryPort":            {},
	"registryUsername":        {},
	"registryPassword":        {},
	"defaultVIP":              {},
	"disableApparmor":         {},
}

func mergeRootfsUpgradeEnv(imageDefaults, existingRootfsEnv, specEnv, extraEnvs map[string]string, kubeVersion string) map[string]string {
	var preservedExisting map[string]string
	if len(existingRootfsEnv) > 0 {
		for k, v := range existingRootfsEnv {
			if _, ok := rootfsUpgradePreservedEnvKeys[k]; !ok {
				continue
			}
			if preservedExisting == nil {
				preservedExisting = make(map[string]string)
			}
			preservedExisting[k] = v
		}
	}
	merged := maps.Merge(imageDefaults, preservedExisting, specEnv, extraEnvs)
	if kubeVersion != "" {
		if _, inExtra := extraEnvs[v2.ImageKubeVersionEnvSysKey]; !inExtra {
			if _, inSpec := specEnv[v2.ImageKubeVersionEnvSysKey]; !inSpec {
				if _, exists := merged[v2.ImageKubeVersionEnvSysKey]; exists {
					merged[v2.ImageKubeVersionEnvSysKey] = kubeVersion
				}
			}
		}
	}
	return merged
}

func inspectOrPullImageForArchs(bdah buildah.Interface, image string, clusterArchs []string) (*buildah.InspectOutput, error) {
	oci, err := inspectImageForArchs(bdah, image, clusterArchs)
	if err == nil {
		return oci, nil
	}

	var lastPullErr error
	if len(clusterArchs) == 1 && clusterArchs[0] == goruntime.GOARCH {
		if pullErr := bdah.Pull([]string{image}, buildah.WithPullPolicyOption(buildah.PullIfMissing.String())); pullErr == nil {
			if retryOCI, retryErr := inspectImageForArchs(bdah, image, clusterArchs); retryErr == nil {
				return retryOCI, nil
			}
		} else {
			lastPullErr = pullErr
		}
		if lastPullErr != nil {
			return nil, fmt.Errorf("failed to pull image %s after local inspect failed (%v): %w", image, err, lastPullErr)
		}
		return nil, err
	}

	if resolver, ok := bdah.(buildah.PlatformImageResolver); ok {
		for _, arch := range clusterArchs {
			pf := ociv1.Platform{OS: "linux", Architecture: arch}
			resolved, resErr := resolver.ResolveImageForPlatform(image, pf)
			if resErr != nil || resolved == "" {
				continue
			}
			if pullErr := bdah.Pull(
				[]string{resolved},
				buildah.WithPullPolicyOption(buildah.PullIfMissing.String()),
				buildah.WithPlatformOption(pf),
			); pullErr == nil {
				if retryOCI, retryErr := inspectImageForArchs(bdah, image, clusterArchs); retryErr == nil {
					return retryOCI, nil
				}
			} else {
				lastPullErr = pullErr
			}
		}
	}

	pullOpts := []buildah.FlagSetter{buildah.WithPullPolicyOption(buildah.PullIfMissing.String())}
	if len(clusterArchs) == 1 && clusterArchs[0] != "" {
		pullOpts = append(pullOpts, buildah.WithPlatformOption(ociv1.Platform{OS: "linux", Architecture: clusterArchs[0]}))
	}
	if pullErr := bdah.Pull([]string{image}, pullOpts...); pullErr == nil {
		if retryOCI, retryErr := inspectImageForArchs(bdah, image, clusterArchs); retryErr == nil {
			return retryOCI, nil
		}
	} else {
		lastPullErr = pullErr
	}
	if lastPullErr != nil {
		return nil, fmt.Errorf("failed to pull image %s after local inspect failed (%v): %w", image, err, lastPullErr)
	}
	return nil, err
}

func mountRootfsImageForArchs(
	bdah buildah.Interface,
	cluster *v2.Cluster,
	img string,
	archs []string,
	extraEnvs map[string]string,
) ([]v2.MountImage, error) {
	multiArch := len(archs) > 1
	needPlatformResolve := multiArch || (len(archs) == 1 && archs[0] != goruntime.GOARCH)
	specEnv := maps.FromSlice(cluster.Spec.Env)

	existingEnvForArch := func(arch string) map[string]string {
		if existing := cluster.GetRootfsImageByArch(arch); existing != nil {
			return existing.Env
		}
		if fallback := cluster.GetRootfsImage(); fallback != nil {
			return fallback.Env
		}
		return nil
	}

	if !needPlatformResolve {
		if err := bdah.Pull([]string{img}, buildah.WithPullPolicyOption(buildah.PullIfMissing.String())); err != nil {
			return nil, err
		}
		ctrName := rand.Generator(8)
		bderInfo, err := bdah.Create(ctrName, img)
		if err != nil {
			return nil, err
		}
		mount := &v2.MountImage{
			Name:       bderInfo.Container,
			MountPoint: bderInfo.MountPoint,
			ImageName:  img,
		}
		if err = ociToImageMountFromRef(bdah, mount, img); err != nil {
			if bderInfo.Container != "" {
				if delErr := bdah.Delete(bderInfo.Container); delErr != nil {
					logger.Warn("failed to cleanup container %s after rootfs inspect failure: %v", bderInfo.Container, delErr)
				}
			}
			return nil, err
		}
		targetArch := ""
		if len(archs) > 0 {
			targetArch = archs[0]
		}
		mount.Env = mergeRootfsUpgradeEnv(mount.Env, existingEnvForArch(targetArch), specEnv, extraEnvs, mount.KubeVersion())
		// Append rather than overwriting any existing mount slot so same-tag
		// ForceOverride upgrades preserve old mounts/containers until
		// UpgradeIfNeed succeeds and ReplaceRootfsImage atomically swaps them.
		cluster.Status.Mounts = append(cluster.Status.Mounts, *mount)
		return []v2.MountImage{*mount}, nil
	}

	resolver, hasResolver := bdah.(buildah.PlatformImageResolver)
	if multiArch && !hasResolver {
		return nil, fmt.Errorf("buildah client does not support multi-platform resolution required for RootfsImage %s on architectures %v", img, archs)
	}

	staged := make([]v2.MountImage, 0, len(archs))
	createdContainers := make([]string, 0, len(archs))
	cleanupCreated := func() {
		for _, name := range createdContainers {
			if name == "" {
				continue
			}
			if delErr := bdah.Delete(name); delErr != nil {
				logger.Warn("failed to cleanup container %s after rootfs mount failure: %v", name, delErr)
			}
		}
	}

	for _, arch := range archs {
		pf := ociv1.Platform{OS: "linux", Architecture: arch}
		pullRef := img
		if hasResolver {
			resolved, resErr := resolver.ResolveImageForPlatform(img, pf)
			if resErr != nil {
				cleanupCreated()
				return nil, fmt.Errorf("failed to resolve RootfsImage %s for linux/%s: %w", img, arch, resErr)
			}
			pullRef = resolved
		}
		platformOpt := buildah.WithPlatformOption(pf)
		pullOpts := []buildah.FlagSetter{
			buildah.WithPullPolicyOption(buildah.PullIfMissing.String()),
			platformOpt,
		}
		createOpts := []buildah.FlagSetter{platformOpt}

		if err := bdah.Pull([]string{pullRef}, pullOpts...); err != nil {
			cleanupCreated()
			return nil, fmt.Errorf("failed to pull RootfsImage %s for linux/%s: %w", img, arch, err)
		}
		ctrName := rand.Generator(8)
		bderInfo, err := bdah.Create(ctrName, pullRef, createOpts...)
		if err != nil {
			cleanupCreated()
			return nil, fmt.Errorf("failed to create container for RootfsImage %s (linux/%s): %w", img, arch, err)
		}
		createdContainers = append(createdContainers, bderInfo.Container)

		mount := &v2.MountImage{
			Name:       bderInfo.Container,
			MountPoint: bderInfo.MountPoint,
			ImageName:  img,
			Arch:       arch,
		}
		if err = ociToImageMountFromRef(bdah, mount, pullRef); err != nil {
			cleanupCreated()
			return nil, err
		}
		mount.Env = mergeRootfsUpgradeEnv(mount.Env, existingEnvForArch(arch), specEnv, extraEnvs, mount.KubeVersion())
		staged = append(staged, *mount)
	}

	// Append staged mounts rather than overwriting existing slots so same-tag
	// ForceOverride upgrades keep old mounts/containers intact until
	// UpgradeIfNeed succeeds and ReplaceRootfsImage atomically swaps them.
	cluster.Status.Mounts = append(cluster.Status.Mounts, staged...)
	return staged, nil
}

func (c *InstallProcessor) PreProcess(cluster *v2.Cluster) error {
	logger.Info("Executing PreProcess Pipeline in InstallProcessor")

	origMounts := append([]v2.MountImage(nil), cluster.Status.Mounts...)
	var rollbackSpecImage v2.ImageList
	if c.ClusterFile != nil && c.ClusterFile.GetCluster() != nil && c.ClusterFile.GetCluster() != cluster {
		rollbackSpecImage = append(v2.ImageList(nil), c.ClusterFile.GetCluster().Spec.Image...)
	} else {
		rollbackSpecImage = append(v2.ImageList(nil), cluster.Spec.Image...)
	}
	origNewMountsLen := len(c.NewMounts)
	committed := false
	defer func() {
		if committed {
			return
		}
		if c.Buildah != nil {
			for _, m := range c.NewMounts[origNewMountsLen:] {
				if m.Name != "" {
					if delErr := c.Buildah.Delete(m.Name); delErr != nil {
						logger.Warn("failed to cleanup container %s after PreProcess rollback: %v", m.Name, delErr)
					}
				}
			}
		}
		c.NewMounts = c.NewMounts[:origNewMountsLen]
		cluster.Status.Mounts = origMounts
		cluster.Spec.Image = rollbackSpecImage
	}()

	clusterArchs := c.resolveClusterArchs(cluster)
	c.clusterArchs = clusterArchs

	imageTypes := sets.NewString()
	imageTypeByName := make(map[string]string, len(c.NewImages))
	kubeVersionByName := make(map[string]string, len(c.NewImages))
	for _, image := range c.NewImages {
		oci, err := inspectOrPullImageForArchs(c.Buildah, image, clusterArchs)
		if err != nil {
			return err
		}
		imgType := string(v2.AppImage)
		if oci.OCIv1 != nil && oci.OCIv1.Config.Labels != nil {
			if t := maps.GetFromKeys(oci.OCIv1.Config.Labels, v2.ImageTypeKeys...); t != "" {
				imgType = t
			}
			if kv := oci.OCIv1.Config.Labels[v2.ImageKubeVersionKey]; kv != "" {
				kubeVersionByName[image] = kv
			}
		}
		imageTypes.Insert(imgType)
		imageTypeByName[image] = imgType
	}

	if len(clusterArchs) > 1 && imageTypes.Has(string(v2.PatchImage)) {
		return fmt.Errorf("installing PatchImage on a mixed-architecture cluster (architectures: %s) is not supported yet; only RootfsImage upgrade and AppImage installation are supported on mixed-arch clusters", strings.Join(clusterArchs, ", "))
	}

	// Pre-validate Kubernetes upgrade semver before probing/pulling/mounting
	// so invalid jumps or downgrades fail closed without touching cluster state.
	if imageTypes.Has(string(v2.RootfsImage)) {
		var rootfsImages []string
		seenRootfs := sets.NewString()
		for _, img := range c.NewImages {
			if imageTypeByName[img] == string(v2.RootfsImage) && !seenRootfs.Has(img) {
				seenRootfs.Insert(img)
				rootfsImages = append(rootfsImages, img)
			}
		}
		if len(rootfsImages) > 1 {
			return fmt.Errorf("cannot apply multiple different RootfsImages in a single command (%s); upgrade one RootfsImage at a time", strings.Join(rootfsImages, ", "))
		}

		existingRootfsMounts := cluster.GetRootfsImages()
		for _, img := range rootfsImages {
			targetVer := kubeVersionByName[img]
			if targetVer == "" {
				continue
			}
			for _, currRootfs := range existingRootfsMounts {
				if currRootfs.KubeVersion() == "" {
					continue
				}
				if err := validateKubeUpgradeVersion(currRootfs.KubeVersion(), targetVer); err != nil {
					return err
				}
			}
		}
		var err error
		clusterArchs, err = c.ensureHostArchsForRootfsUpgrade(cluster, clusterArchs)
		if err != nil {
			return err
		}
		if len(clusterArchs) > 1 && imageTypes.Has(string(v2.PatchImage)) {
			return fmt.Errorf("installing PatchImage on a mixed-architecture cluster (architectures: %s) is not supported yet; only RootfsImage upgrade and AppImage installation are supported on mixed-arch clusters", strings.Join(clusterArchs, ", "))
		}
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
		imgType := imageTypeByName[img]
		existingMounts := findMountsByImageName(cluster.Status.Mounts, img)
		if len(existingMounts) > 0 {
			if !ForceOverride {
				continue
			}
			// For RootfsImage same-tag ForceOverride, keep old mounts and
			// containers intact so mountRootfsImageForArchs can preserve
			// instance-level env and rollback cleanly on failure; old containers
			// are cleaned up by UpgradeIfNeed after ReplaceRootfsImage succeeds.
			if imgType != string(v2.RootfsImage) {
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
		}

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
		if imgType == string(v2.RootfsImage) {
			newMounts, err := mountRootfsImageForArchs(c.Buildah, cluster, img, clusterArchs, c.ExtraEnvs)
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
			if bderInfo.Container != "" {
				if delErr := c.Buildah.Delete(bderInfo.Container); delErr != nil {
					logger.Warn("failed to cleanup container %s after inspect failure: %v", bderInfo.Container, delErr)
				}
			}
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
	committed = true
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
		prevRootfsMounts := cluster.GetRootfsImages()
		//upgrade success; replace the old cluster mount
		cluster.ReplaceRootfsImage()
		c.cleanupReplacedRootfsContainers(prevRootfsMounts, cluster.GetRootfsImages())
	}
	return nil
}

func (c *InstallProcessor) cleanupReplacedRootfsContainers(before, after []v2.MountImage) {
	if c.Buildah == nil || len(before) == 0 {
		return
	}
	activeNames := sets.NewString()
	for _, m := range after {
		if m.Name != "" {
			activeNames.Insert(m.Name)
		}
	}
	deleted := sets.NewString()
	for _, old := range before {
		if old.Name == "" || activeNames.Has(old.Name) || deleted.Has(old.Name) {
			continue
		}
		deleted.Insert(old.Name)
		if err := c.Buildah.Delete(old.Name); err != nil {
			logger.Warn("failed to delete replaced rootfs container %s (%s): %v", old.Name, old.ImageName, err)
		}
	}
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
