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
	"errors"
	"fmt"
	"path"
	"runtime"
	"sort"

	"github.com/containers/storage"
	ociv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/exp/slices"

	"github.com/labring/sealos/pkg/buildah"
	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/exec"
	"github.com/labring/sealos/pkg/filesystem/registry"
	"github.com/labring/sealos/pkg/ssh"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/confirm"
	"github.com/labring/sealos/pkg/utils/file"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/maps"
	"github.com/labring/sealos/pkg/utils/rand"
)

type Interface interface {
	// Execute :according to the difference of desired cluster to do cluster apply.
	Execute(cluster *v2.Cluster) error
}

// compatible with older sealos versions
func SyncNewVersionConfig(clusterName string) {
	d := constants.NewPathResolver(clusterName)
	if !file.IsExist(d.PkiPath()) {
		src, target := path.Join(d.Root(), constants.PkiDirName), d.PkiPath()
		logger.Info("sync new version copy pki config: %s %s", src, target)
		_ = file.RecursionCopy(src, target)
	}
	if !file.IsExist(d.EtcPath()) {
		src, target := path.Join(d.Root(), constants.EtcDirName), d.EtcPath()
		logger.Info("sync new version copy etc config: %s %s", src, target)
		_ = file.RecursionCopy(src, target)
	}
}

func SyncClusterStatus(cluster *v2.Cluster, bdah buildah.Interface, reset bool) error {
	if cluster.Status.Mounts == nil {
		containers, err := bdah.ListContainers()
		if err != nil {
			return err
		}
		cluster.Status.Mounts = make([]v2.MountImage, 0)
		for _, ctr := range containers {
			bderInfo, err := bdah.InspectContainer(ctr.ContainerName)
			if err != nil {
				return err
			}
			mount := &v2.MountImage{
				MountPoint: bderInfo.MountPoint,
				ImageName:  ctr.ImageName,
				Name:       ctr.ContainerName,
			}
			if err = OCIToImageMount(bdah, mount); err != nil {
				return err
			}

			if reset || slices.Contains(cluster.Spec.Image, ctr.ImageName) {
				cluster.Status.Mounts = append(cluster.Status.Mounts, *mount)
			}
		}
	}
	logger.Debug("sync cluster status is: %s", cluster.String())
	return nil
}

type imageInspector interface {
	InspectImage(imgName string, opts ...string) (*buildah.InspectOutput, error)
}

func inspectImage(iist imageInspector, image string) (*buildah.InspectOutput, error) {
	ret, err := iist.InspectImage(image)
	if err != nil {
		if errors.Is(err, storage.ErrImageUnknown) || errors.Is(err, storage.ErrNotAnImage) {
			logger.Debug("cannot find image in local storage, trying to inspect from remote")
			ret, err = iist.InspectImage(image, "docker")
		}
	}
	return ret, err
}

func OCIToImageMount(inspector imageInspector, mount *v2.MountImage) error {
	return ociToImageMountFromRef(inspector, mount, mount.ImageName)
}

func ociToImageMountFromRef(inspector imageInspector, mount *v2.MountImage, inspectRef string) error {
	oci, err := inspectImage(inspector, inspectRef)
	if err != nil {
		return err
	}
	if oci == nil || oci.OCIv1 == nil {
		return fmt.Errorf("failed to inspect image %s: empty OCI metadata", inspectRef)
	}

	mount.Env = maps.FromSlice(oci.OCIv1.Config.Env)
	delete(mount.Env, "PATH")
	// mount.Entrypoint
	var entrypoint []string
	for _, cmd := range oci.OCIv1.Config.Entrypoint {
		if cmd == "/bin/sh" || cmd == "-c" {
			continue
		}
		entrypoint = append(entrypoint, cmd)
	}
	mount.Entrypoint = entrypoint

	//mount.Cmd
	cmds := oci.OCIv1.Config.Cmd
	var newCMDs []string
	for _, cmd := range cmds {
		if cmd == "/bin/sh" || cmd == "-c" {
			continue
		}
		newCMDs = append(newCMDs, cmd)
	}
	mount.Cmd = newCMDs
	mount.Labels = oci.OCIv1.Config.Labels
	imageType := v2.AppImage
	typeKey := maps.GetFromKeys(mount.Labels, v2.ImageTypeKeys...)
	if typeKey != "" {
		imageType = v2.ImageType(typeKey)
	}
	mount.Type = imageType
	if mount.Arch == "" && oci.OCIv1.Architecture != "" && (mount.IsRootFs() || mount.IsPatch()) {
		mount.Arch = v2.NormalizeArch(oci.OCIv1.Architecture)
	}
	return nil
}

func ConfirmDeleteNodes() error {
	if !ForceDelete {
		prompt := "are you sure to delete these nodes?"
		cancel := "you have canceled to delete these nodes !"
		if pass, err := confirm.Confirm(prompt, cancel); err != nil {
			return err
		} else if !pass {
			return ErrCancelled
		}
	}
	return nil
}

// DetectHostsArch probes target hosts in parallel via SSH `uname -m` and returns
// a host->arch map and sorted deduplicated architecture list.
func DetectHostsArch(execer exec.Interface, hosts []string) (map[string]string, []string, error) {
	return exec.DetectHostsArch(execer, hosts)
}

func detectClusterHostsArch(cluster *v2.Cluster, hosts []string) (map[string]string, []string, error) {
	if len(hosts) == 0 {
		return map[string]string{}, nil, nil
	}
	sshClient := ssh.NewCacheClientFromCluster(cluster, true)
	execer, err := exec.New(sshClient)
	if err != nil {
		return nil, nil, err
	}
	return exec.DetectHostsArch(execer, hosts)
}

func uniqueHostList(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var result []string
	for _, group := range groups {
		for _, h := range group {
			if h == "" {
				continue
			}
			if _, ok := seen[h]; ok {
				continue
			}
			seen[h] = struct{}{}
			result = append(result, h)
		}
	}
	return result
}

func MirrorRegistry(cluster *v2.Cluster, mounts []v2.MountImage) error {
	return mirrorRegistry(cluster, mounts, false)
}

func MirrorRegistryWithMerge(cluster *v2.Cluster, mounts []v2.MountImage) error {
	return mirrorRegistry(cluster, mounts, true)
}

func mirrorRegistry(cluster *v2.Cluster, mounts []v2.MountImage, forceMerge bool) error {
	registries := cluster.GetRegistryIPAndPortList()
	logger.Debug("registry nodes is: %+v", registries)
	sshClient := ssh.NewCacheClientFromCluster(cluster, true)
	execer, err := exec.New(sshClient)
	if err != nil {
		return err
	}
	var syncer = registry.New(constants.NewPathResolver(cluster.GetName()), execer, mounts)
	if forceMerge {
		syncer = registry.NewWithMerge(constants.NewPathResolver(cluster.GetName()), execer, mounts)
	}
	return syncer.Sync(context.Background(), registries...)
}

func getIndexOfContainerInMounts(mounts []v2.MountImage, imageName string, arch ...string) int {
	targetArch := ""
	if len(arch) > 0 {
		targetArch = v2.NormalizeArch(arch[0])
	}
	legacyIdx := -1
	for idx, m := range mounts {
		if m.ImageName != imageName {
			continue
		}
		if targetArch == "" {
			return idx
		}
		if m.Arch != "" && v2.NormalizeArch(m.Arch) == targetArch {
			return idx
		}
		if m.Arch == "" && legacyIdx == -1 && targetArch == runtime.GOARCH {
			legacyIdx = idx
		}
	}
	return legacyIdx
}

func normalizeTargetArchs(targetArchs []string) ([]string, bool) {
	archSet := make(map[string]struct{})
	for _, a := range targetArchs {
		norm := v2.NormalizeArch(a)
		if norm == "" {
			continue
		}
		archSet[norm] = struct{}{}
	}
	if len(archSet) == 0 {
		return []string{runtime.GOARCH}, false
	}
	archs := make([]string, 0, len(archSet))
	for a := range archSet {
		archs = append(archs, a)
	}
	sort.Strings(archs)
	return archs, true
}

func inspectImageForArchs(bdah buildah.Interface, img string, archs []string) (*buildah.InspectOutput, error) {
	info, err := inspectImage(bdah, img)
	if err == nil {
		return info, nil
	}
	if resolver, ok := bdah.(buildah.PlatformImageResolver); ok {
		for _, arch := range archs {
			resolved, resErr := resolver.ResolveImageForPlatform(img, ociv1.Platform{OS: "linux", Architecture: arch})
			if resErr == nil && resolved != "" && resolved != img {
				if altInfo, altErr := inspectImage(bdah, resolved); altErr == nil {
					return altInfo, nil
				}
			}
		}
	}
	return nil, err
}

func hasMultiArchMounts(mounts []v2.MountImage) bool {
	archSet := make(map[string]struct{})
	for i := range mounts {
		if mounts[i].Arch != "" {
			archSet[v2.NormalizeArch(mounts[i].Arch)] = struct{}{}
		}
	}
	return len(archSet) > 1
}

func findExplicitArchMountIndex(mounts []v2.MountImage, imageName, arch string) int {
	targetArch := v2.NormalizeArch(arch)
	for idx, m := range mounts {
		if m.ImageName == imageName && m.Arch != "" && v2.NormalizeArch(m.Arch) == targetArch {
			return idx
		}
	}
	return -1
}

func findMountsByImageName(mounts []v2.MountImage, imageName string) []v2.MountImage {
	var ret []v2.MountImage
	for _, m := range mounts {
		if m.ImageName == imageName {
			ret = append(ret, m)
		}
	}
	return ret
}

func removeMountsByImageName(mounts []v2.MountImage, imageName string) []v2.MountImage {
	ret := make([]v2.MountImage, 0, len(mounts))
	for _, m := range mounts {
		if m.ImageName != imageName {
			ret = append(ret, m)
		}
	}
	return ret
}

func upsertMountByImageAndArch(mounts []v2.MountImage, mount v2.MountImage) []v2.MountImage {
	targetArch := v2.NormalizeArch(mount.Arch)
	for idx := range mounts {
		if mounts[idx].ImageName == mount.ImageName && v2.NormalizeArch(mounts[idx].Arch) == targetArch {
			mounts[idx] = mount
			return mounts
		}
	}
	return append(mounts, mount)
}

// mountAppImageForArchs pulls and mounts an AppImage across targetArchs.
// When len(archs) > 1 or the target arch differs from runtime.GOARCH, each
// target architecture is resolved to its immutable digest via
// PlatformImageResolver and mounted in an isolated container keyed by
// (ImageName, Arch). Single-arch AppImages degrade gracefully: unsupported
// platforms log a warning and are skipped, and if no target platform matches,
// it falls back to pulling and mounting the default image manifest.
func mountAppImageForArchs(
	bdah buildah.Interface,
	cluster *v2.Cluster,
	img string,
	archs []string,
	reuseExisting bool,
	extraEnvs map[string]string,
) ([]v2.MountImage, error) {
	multiArch := len(archs) > 1
	needMultiPlatform := multiArch || (len(archs) == 1 && archs[0] != runtime.GOARCH)

	mountSingleDefault := func() (*v2.MountImage, error) {
		if err := bdah.Pull([]string{img}, buildah.WithPullPolicyOption(buildah.PullIfMissing.String())); err != nil {
			return nil, err
		}
		idx := -1
		if reuseExisting {
			idx = getIndexOfContainerInMounts(cluster.Status.Mounts, img)
		}
		ctrName := rand.Generator(8)
		if idx >= 0 {
			ctrName = cluster.Status.Mounts[idx].Name
		}
		bderInfo, err := bdah.Create(ctrName, img)
		if err != nil {
			return nil, err
		}
		mount := &v2.MountImage{
			Name:       bderInfo.Container,
			ImageName:  img,
			MountPoint: bderInfo.MountPoint,
		}
		if err = ociToImageMountFromRef(bdah, mount, img); err != nil {
			if idx < 0 && bderInfo.Container != "" {
				if delErr := bdah.Delete(bderInfo.Container); delErr != nil {
					logger.Warn("failed to cleanup container %s after app image inspect failure: %v", bderInfo.Container, delErr)
				}
			}
			return nil, err
		}
		if idx >= 0 {
			mount.Env = maps.Merge(mount.Env, cluster.Status.Mounts[idx].Env)
		}
		if len(extraEnvs) > 0 {
			mount.Env = maps.Merge(mount.Env, extraEnvs)
		}
		if idx >= 0 {
			cluster.Status.Mounts[idx] = *mount
		} else {
			cluster.Status.Mounts = upsertMountByImageAndArch(cluster.Status.Mounts, *mount)
		}
		return mount, nil
	}

	if !needMultiPlatform {
		m, err := mountSingleDefault()
		if err != nil {
			return nil, err
		}
		return []v2.MountImage{*m}, nil
	}

	resolver, hasResolver := bdah.(buildah.PlatformImageResolver)
	if !hasResolver {
		logger.Warn("buildah client does not support multi-platform resolution for app image %s; falling back to default image manifest", img)
		m, err := mountSingleDefault()
		if err != nil {
			return nil, err
		}
		return []v2.MountImage{*m}, nil
	}

	type stagedMount struct {
		idx   int
		mount v2.MountImage
	}
	staged := make([]stagedMount, 0, len(archs))
	createdNewContainers := make([]string, 0, len(archs))
	cleanupCreated := func() {
		for _, name := range createdNewContainers {
			if name == "" {
				continue
			}
			if delErr := bdah.Delete(name); delErr != nil {
				logger.Warn("failed to cleanup container %s after partial app image mount failure: %v", name, delErr)
			}
		}
	}

	for _, arch := range archs {
		pf := ociv1.Platform{OS: "linux", Architecture: arch}
		resolved, resErr := resolver.ResolveImageForPlatform(img, pf)
		if resErr != nil {
			logger.Warn("app image %s does not provide platform linux/%s (%v); skipping extra arch mirror", img, arch, resErr)
			continue
		}
		pullRef := resolved
		platformOpt := buildah.WithPlatformOption(pf)
		pullOpts := []buildah.FlagSetter{
			buildah.WithPullPolicyOption(buildah.PullIfMissing.String()),
			platformOpt,
		}
		createOpts := []buildah.FlagSetter{platformOpt}

		if err := bdah.Pull([]string{pullRef}, pullOpts...); err != nil {
			cleanupCreated()
			return nil, fmt.Errorf("failed to pull app image %s for linux/%s: %w", img, arch, err)
		}
		idx := -1
		if reuseExisting {
			idx = getIndexOfContainerInMounts(cluster.Status.Mounts, img, arch)
		}
		ctrName := rand.Generator(8)
		if idx >= 0 {
			ctrName = cluster.Status.Mounts[idx].Name
		}
		bderInfo, err := bdah.Create(ctrName, pullRef, createOpts...)
		if err != nil {
			cleanupCreated()
			return nil, fmt.Errorf("failed to create container for app image %s (linux/%s): %w", img, arch, err)
		}
		if idx < 0 {
			createdNewContainers = append(createdNewContainers, bderInfo.Container)
		}
		mount := &v2.MountImage{
			Name:       bderInfo.Container,
			ImageName:  img,
			MountPoint: bderInfo.MountPoint,
			Arch:       arch,
		}
		if err = ociToImageMountFromRef(bdah, mount, pullRef); err != nil {
			cleanupCreated()
			return nil, err
		}
		if idx >= 0 {
			mount.Env = maps.Merge(mount.Env, cluster.Status.Mounts[idx].Env)
		}
		if len(extraEnvs) > 0 {
			mount.Env = maps.Merge(mount.Env, extraEnvs)
		}
		staged = append(staged, stagedMount{idx: idx, mount: *mount})
	}

	if len(staged) == 0 {
		logger.Warn("app image %s did not match any target platform %v; falling back to default image manifest", img, archs)
		m, err := mountSingleDefault()
		if err != nil {
			return nil, err
		}
		return []v2.MountImage{*m}, nil
	}

	mounted := make([]v2.MountImage, 0, len(staged))
	for _, item := range staged {
		if item.idx >= 0 {
			cluster.Status.Mounts[item.idx] = item.mount
		} else {
			cluster.Status.Mounts = upsertMountByImageAndArch(cluster.Status.Mounts, item.mount)
		}
		mounted = append(mounted, item.mount)
	}

	return mounted, nil
}

func MountClusterImages(bdah buildah.Interface, cluster *v2.Cluster, skipApp bool, targetArchs ...string) error {
	if cluster.Status.Mounts == nil {
		cluster.Status.Mounts = make([]v2.MountImage, 0)
	}
	archs, explicitArchs := normalizeTargetArchs(targetArchs)
	multiArch := len(archs) > 1

	var hasRootfsType bool
	activeRootfs := cluster.GetRootfsImage()
	var obsoleteRootfs []string
	for _, img := range cluster.Spec.Image {
		info, err := inspectImageForArchs(bdah, img, archs)
		if err != nil {
			if skipApp {
				continue
			}
			return err
		}
		var imageType string
		if info.OCIv1 != nil && info.OCIv1.Config.Labels != nil {
			imageType = maps.GetFromKeys(info.OCIv1.Config.Labels, v2.ImageTypeKeys...)
			imageVersion := maps.GetFromKeys(info.OCIv1.Config.Labels, v2.ImageVersionKeys...)
			if imageType == string(v2.RootfsImage) {
				// Older inventories retained replaced rootfs names in spec.image.
				// Scaling must distribute the committed rootfs, including when an
				// old image happens to be inspected before the active image.
				if skipApp && activeRootfs != nil && activeRootfs.ImageName != img {
					obsoleteRootfs = append(obsoleteRootfs, img)
					continue
				}
				if !slices.Contains(v2.ImageVersionList, imageVersion) {
					return fmt.Errorf("can't apply rootfs type images and version %s not %+v",
						imageVersion, v2.ImageVersionList)
				}
				hasRootfsType = true
			}
		}
		isApp := imageType == "" || imageType == string(v2.AppImage)
		if isApp && skipApp {
			// then it's an application type image
			continue
		}

		// Application images may carry per-arch offline container images in
		// registry/ (e.g. Calico/Cilium/OpenEBS). On multi-arch or cross-arch
		// clusters, pull/mount each supported architecture with graceful
		// fallback for single-arch AppImages.
		if isApp {
			if _, err = mountAppImageForArchs(bdah, cluster, img, archs, true, nil); err != nil {
				return err
			}
			continue
		}

		// Rootfs and patch images are mounted per target architecture.
		for _, arch := range archs {
			pullRef := img
			pullOpts := []buildah.FlagSetter{buildah.WithPullPolicyOption(buildah.PullIfMissing.String())}
			var createOpts []buildah.FlagSetter

			inspectedArch := ""
			if info.OCIv1 != nil {
				inspectedArch = v2.NormalizeArch(info.OCIv1.Architecture)
			}
			needPlatformResolve := multiArch || arch != runtime.GOARCH || (inspectedArch != "" && inspectedArch != arch)
			if needPlatformResolve {
				pf := ociv1.Platform{OS: "linux", Architecture: arch}
				if resolver, ok := bdah.(buildah.PlatformImageResolver); ok {
					resolved, resErr := resolver.ResolveImageForPlatform(img, pf)
					if resErr != nil {
						return fmt.Errorf("failed to resolve image %s for linux/%s: %w", img, arch, resErr)
					}
					pullRef = resolved
				}
				platformOpt := buildah.WithPlatformOption(pf)
				pullOpts = append(pullOpts, platformOpt)
				createOpts = append(createOpts, platformOpt)
			}

			if err = bdah.Pull([]string{pullRef}, pullOpts...); err != nil {
				return err
			}

			var idx int
			if explicitArchs || multiArch || arch != runtime.GOARCH {
				idx = getIndexOfContainerInMounts(cluster.Status.Mounts, img, arch)
			} else {
				idx = getIndexOfContainerInMounts(cluster.Status.Mounts, img)
			}
			var ctrName string
			if idx >= 0 {
				ctrName = cluster.Status.Mounts[idx].Name
			} else {
				ctrName = rand.Generator(8)
			}
			// recreate container anyway, this function call will remount the mount point of the image
			// since after the host reboot, the `merged` dir will become an empty dir when we using `overlayfs` as driver
			bderInfo, err := bdah.Create(ctrName, pullRef, createOpts...)
			if err != nil {
				return err
			}
			mount := &v2.MountImage{
				Name:       bderInfo.Container,
				ImageName:  img,
				MountPoint: bderInfo.MountPoint,
			}
			if explicitArchs || multiArch || arch != runtime.GOARCH {
				mount.Arch = arch
			}
			if err = ociToImageMountFromRef(bdah, mount, pullRef); err != nil {
				return err
			}
			if idx >= 0 {
				mount.Env = maps.Merge(mount.Env, cluster.Status.Mounts[idx].Env)
				cluster.Status.Mounts[idx] = *mount
			} else {
				cluster.Status.Mounts = append(cluster.Status.Mounts, *mount)
			}
		}
	}

	if !hasRootfsType {
		return errors.New("can't apply application type images only since RootFS type image is not applied yet")
	}
	images := cluster.Spec.Image[:0]
	for _, image := range cluster.Spec.Image {
		if !slices.Contains(obsoleteRootfs, image) {
			images = append(images, image)
		}
	}
	cluster.Spec.Image = images
	mounts := cluster.Status.Mounts[:0]
	for _, mount := range cluster.Status.Mounts {
		if !slices.Contains(obsoleteRootfs, mount.ImageName) {
			mounts = append(mounts, mount)
		}
	}
	cluster.Status.Mounts = mounts
	return nil
}
