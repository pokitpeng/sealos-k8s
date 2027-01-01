/*
Copyright 2022 cuisongliu@qq.com.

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
- Added multi-arch mount selection helpers and per-arch rootfs replacement.
- Added Cluster.GetCRIEndpoint, Cluster.GetCRIConfig, and Cluster.GetCRIBinDir
  to read isolated CRI runtime configuration from rootfs environment variables.
Modified Notice (sealos-k8s, 2027-01-01):
- Grouped rootfs replacement by EffectiveArch() so legacy single-arch mounts
  with empty Arch are cleanly replaced when upgraded to explicit-Arch mounts.
*/

package v1beta1

import (
	"strings"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/exp/slices"
	"k8s.io/apimachinery/pkg/util/sets"

	stringsutil "github.com/labring/sealos/pkg/utils/strings"

	"github.com/labring/sealos/pkg/utils/iputils"
	"github.com/labring/sealos/pkg/utils/maps"
)

func (c *Cluster) GetMasterIPList() []string {
	return iputils.GetHostIPs(c.GetMasterIPAndPortList())
}

func (c *Cluster) GetMasterIPAndPortList() []string {
	return c.GetIPSByRole(MASTER)
}

func (c *Cluster) GetNodeIPList() []string {
	return iputils.GetHostIPs(c.GetIPSByRole(NODE))
}

func (c *Cluster) GetNodeIPAndPortList() []string {
	return c.GetIPSByRole(NODE)
}

func (c *Cluster) GetRegistryIP() string {
	return iputils.GetHostIP(c.GetRegistryIPAndPort())
}

func (c *Cluster) GetRegistryIPAndPort() string {
	return c.GetRegistryIPAndPortList()[0]
}

func (c *Cluster) GetRegistryIPList() []string {
	return iputils.GetHostIPs(c.GetRegistryIPAndPortList())
}

func (c *Cluster) GetRegistryIPAndPortList() []string {
	ret := c.GetIPSByRole(REGISTRY)
	if len(ret) == 0 {
		ret = []string{c.GetMaster0IPAndPort()}
	}
	return ret
}

func (c *Cluster) GetMaster0IP() string {
	master0 := c.GetMaster0IPAndPort()
	if master0 == "" {
		return ""
	}
	return iputils.GetHostIP(master0)
}

func (c *Cluster) GetMaster0IPAndPort() string {
	if len(c.Spec.Hosts) == 0 {
		return ""
	}
	for _, host := range c.Spec.Hosts {
		for _, role := range host.Roles {
			if role == MASTER {
				if len(host.IPS) == 0 {
					return ""
				}
				return host.IPS[0]
			}
		}
	}
	return ""
}

func (c *Cluster) GetIPSByRole(role string) []string {
	var hosts []string
	for _, host := range c.Spec.Hosts {
		for _, hostRole := range host.Roles {
			if role == hostRole {
				hosts = append(hosts, host.IPS...)
			}
		}
	}
	return hosts
}

func (c *Cluster) GetAllIPS() []string {
	var hosts []string
	for _, host := range c.Spec.Hosts {
		hosts = append(hosts, host.IPS...)
	}
	return hosts
}

func (c *Cluster) GetRootfsImage() *MountImage {
	if c == nil || len(c.Status.Mounts) == 0 {
		return nil
	}
	for _, img := range c.Status.Mounts {
		if img.IsRootFs() {
			return &img
		}
	}
	return nil
}

func (c *Cluster) GetRootfsImageByArch(arch string) *MountImage {
	if c == nil || len(c.Status.Mounts) == 0 {
		return nil
	}
	if arch == "" {
		return c.GetRootfsImage()
	}
	target := NormalizeArch(arch)
	var legacy *MountImage
	for i := range c.Status.Mounts {
		img := c.Status.Mounts[i]
		if !img.IsRootFs() {
			continue
		}
		if img.Arch != "" && NormalizeArch(img.Arch) == target {
			cp := img
			return &cp
		}
		if img.Arch == "" && legacy == nil {
			cp := img
			legacy = &cp
		}
	}
	return legacy
}

func (c *Cluster) GetRootfsImages() []MountImage {
	if c == nil || len(c.Status.Mounts) == 0 {
		return nil
	}
	var ret []MountImage
	for _, img := range c.Status.Mounts {
		if img.IsRootFs() {
			ret = append(ret, img)
		}
	}
	return ret
}

// SelectAppMountIndicesForArch selects at most one AppImage mount index per
// logical ImageName for execution/copying on master0. Selection priority for a
// logical AppImage with multiple architecture mounts is:
//  1. Explicit architecture match against targetArch;
//  2. Legacy mount with empty Arch;
//  3. First mount in slice order.
func SelectAppMountIndicesForArch(mounts []MountImage, targetArch string) map[int]bool {
	selected := make(map[int]bool)
	if len(mounts) == 0 {
		return selected
	}
	normTarget := NormalizeArch(targetArch)

	var order []string
	grouped := make(map[string][]int)
	for i := range mounts {
		if !mounts[i].IsApplication() {
			continue
		}
		if mounts[i].ImageName == "" {
			selected[i] = true
			continue
		}
		if _, exists := grouped[mounts[i].ImageName]; !exists {
			order = append(order, mounts[i].ImageName)
		}
		grouped[mounts[i].ImageName] = append(grouped[mounts[i].ImageName], i)
	}

	for _, imgName := range order {
		idxs := grouped[imgName]
		if len(idxs) == 1 {
			selected[idxs[0]] = true
			continue
		}
		chosen := -1
		if normTarget != "" {
			for _, idx := range idxs {
				if mounts[idx].Arch != "" && NormalizeArch(mounts[idx].Arch) == normTarget {
					chosen = idx
					break
				}
			}
		}
		if chosen == -1 {
			for _, idx := range idxs {
				if mounts[idx].Arch == "" {
					chosen = idx
					break
				}
			}
		}
		if chosen == -1 {
			chosen = idxs[0]
		}
		selected[chosen] = true
	}
	return selected
}

// SelectAppMountsForArch returns the deduplicated list of AppImage mounts
// selected for targetArch, preserving original slice order.
func SelectAppMountsForArch(mounts []MountImage, targetArch string) []MountImage {
	selected := SelectAppMountIndicesForArch(mounts, targetArch)
	if len(selected) == 0 {
		return nil
	}
	ret := make([]MountImage, 0, len(selected))
	for i := range mounts {
		if selected[i] {
			ret = append(ret, mounts[i])
		}
	}
	return ret
}

func (c *Cluster) FindImage(name string) (int, *MountImage) {
	for i, img := range c.Status.Mounts {
		if img.ImageName == name {
			return i, &img
		}
	}
	return -1, nil
}

func (c *Cluster) FindImageByArch(name, arch string) (int, *MountImage) {
	target := NormalizeArch(arch)
	for i, img := range c.Status.Mounts {
		if img.ImageName == name && NormalizeArch(img.Arch) == target {
			return i, &img
		}
	}
	return -1, nil
}

func (c *Cluster) ReplaceRootfsImage() {
	if c == nil || len(c.Status.Mounts) < 2 {
		return
	}
	// When upgrading a legacy single-arch cluster (empty Arch) from a
	// cross-architecture operator host, all explicit-Arch rootfs mounts share
	// a single architecture. Fold legacy empty-Arch mounts into that sole
	// explicit architecture group instead of runtime.GOARCH so the old mount
	// and Spec.Image entry are cleanly replaced.
	explicitArchs := sets.NewString()
	for i := range c.Status.Mounts {
		img := c.Status.Mounts[i]
		if !img.IsRootFs() || img.Labels[ImageKubeVersionKey] == "" {
			continue
		}
		if norm := NormalizeArch(img.Arch); norm != "" {
			explicitArchs.Insert(norm)
		}
	}
	legacyArchKey := ""
	if explicitArchs.Len() == 1 {
		legacyArchKey = explicitArchs.List()[0]
	}

	// Group rootfs mounts by normalized architecture so mixed-arch clusters
	// can retain distinct amd64 and arm64 rootfs mounts for the same image.
	var archOrder []string
	archIndices := make(map[string][]int)
	for i := range c.Status.Mounts {
		img := c.Status.Mounts[i]
		if !img.IsRootFs() {
			continue
		}
		if img.Labels[ImageKubeVersionKey] == "" {
			continue
		}
		archKey := NormalizeArch(img.Arch)
		if archKey == "" {
			if legacyArchKey != "" {
				archKey = legacyArchKey
			} else {
				archKey = img.EffectiveArch()
			}
		}
		if _, exists := archIndices[archKey]; !exists {
			archOrder = append(archOrder, archKey)
		}
		archIndices[archKey] = append(archIndices[archKey], i)
	}

	removeSet := make(map[int]bool)
	var replacedImageNames []string
	for _, archKey := range archOrder {
		indices := archIndices[archKey]
		if len(indices) < 2 {
			continue
		}
		winnerIdx := indices[0]
		winnerVer, err := semver.NewVersion(c.Status.Mounts[winnerIdx].Labels[ImageKubeVersionKey])
		if err != nil {
			continue
		}
		for _, candIdx := range indices[1:] {
			candVer, err := semver.NewVersion(c.Status.Mounts[candIdx].Labels[ImageKubeVersionKey])
			if err != nil {
				continue
			}
			// The later image is the requested replacement, including a rebuild of
			// the same Kubernetes version with updated lifecycle tools.
			if winnerVer.LessThan(candVer) || winnerVer.Equal(candVer) {
				replacedImageNames = append(replacedImageNames, c.Status.Mounts[winnerIdx].ImageName)
				c.Status.Mounts[winnerIdx] = c.Status.Mounts[candIdx]
				removeSet[candIdx] = true
				winnerVer = candVer
			} else {
				replacedImageNames = append(replacedImageNames, c.Status.Mounts[candIdx].ImageName)
				removeSet[candIdx] = true
			}
		}
	}

	if len(removeSet) == 0 {
		return
	}

	remaining := make([]MountImage, 0, len(c.Status.Mounts)-len(removeSet))
	stillUsed := sets.NewString()
	for i, img := range c.Status.Mounts {
		if removeSet[i] {
			continue
		}
		remaining = append(remaining, img)
		stillUsed.Insert(img.ImageName)
	}
	c.Status.Mounts = remaining

	for _, name := range replacedImageNames {
		if !stillUsed.Has(name) {
			c.removeReplacedImage(name)
		}
	}
}

func (c *Cluster) removeReplacedImage(name string) {
	images := c.Spec.Image[:0]
	for _, image := range c.Spec.Image {
		if image != name {
			images = append(images, image)
		}
	}
	c.Spec.Image = images
}

func (c *Cluster) SetNewImages(images []string) {
	set := sets.NewString(c.Spec.Image...)
	for _, img := range images {
		if !set.Has(img) {
			c.Spec.Image = append(c.Spec.Image, img)
		}
	}
}

func (c *Cluster) GetAllLabels() map[string]string {
	var imageLabelMap map[string]string
	for _, img := range c.Status.Mounts {
		imageLabelMap = maps.Merge(imageLabelMap, img.Labels)
	}
	return imageLabelMap
}

func (c *Cluster) GetRolesByIP(ip string) []string {
	for _, host := range c.Spec.Hosts {
		if slices.Contains(host.IPS, ip) {
			return host.Roles
		}
	}
	return nil
}

func (c *Cluster) GetDistribution() string {
	root := c.GetRootfsImage()
	if root != nil {
		return maps.GetFromKeys(root.Labels, ImageDistributionKeys...)
	}
	return ""
}

const (
	defaultVIP          = "10.103.97.2"
	DefaultLvsCareImage = "sealos.hub:5000/sealos/lvscare:latest"
)

const (
	ControlPlaneModeRegistered = "registered"
	ControlPlaneModeStandalone = "standalone"
)

func (c *Cluster) IsStandaloneControlPlane() bool {
	return c.Spec.ControlPlaneMode == ControlPlaneModeStandalone
}

func (c *Cluster) GetVIP() string {
	root := c.GetRootfsImage()
	if root != nil {
		vip := maps.GetFromKeys(root.Labels, ImageVIPKey)
		return stringsutil.RenderTextWithEnv(vip, root.Env)
	}
	return defaultVIP
}

func (c *Cluster) GetImageEndpoint() string {
	root := c.GetRootfsImage()
	if root != nil {
		return root.Env[ImageImageEndpointSysKey]
	}
	return "/var/run/image-cri-shim.sock"
}

// GetCRIEndpoint returns the normalized CRI runtime socket path configured via
// SEALOS_SYS_CRI_ENDPOINT on the cluster rootfs image, or empty string if unset.
func (c *Cluster) GetCRIEndpoint() string {
	if c == nil {
		return ""
	}
	if root := c.GetRootfsImage(); root != nil {
		if ep := strings.TrimSpace(root.Env[ImageCRIEndpointSysKey]); ep != "" {
			return strings.TrimPrefix(ep, "unix://")
		}
	}
	return ""
}

// GetCRIConfig returns the container runtime config file path configured via
// SEALOS_SYS_CRI_CONFIG on the cluster rootfs image, or empty string if unset.
func (c *Cluster) GetCRIConfig() string {
	if c == nil {
		return ""
	}
	if root := c.GetRootfsImage(); root != nil {
		if cfg := strings.TrimSpace(root.Env[ImageCRIConfigSysKey]); cfg != "" {
			return cfg
		}
	}
	return ""
}

// GetCRIBinDir returns the isolated CRI binary directory configured via
// SEALOS_SYS_CRI_BIN_DIR on the cluster rootfs image, or empty string if unset.
func (c *Cluster) GetCRIBinDir() string {
	if c == nil {
		return ""
	}
	if root := c.GetRootfsImage(); root != nil {
		if dir := strings.TrimSpace(root.Env[ImageCRIBinDirSysKey]); dir != "" {
			return dir
		}
	}
	return ""
}

func (c *Cluster) GetLvscareImage() string {
	root := c.GetRootfsImage()
	if root != nil {
		vip := maps.GetFromKeys(root.Labels, ImageKubeLvscareImageKey)
		return stringsutil.RenderTextWithEnv(vip, root.Env)
	}
	return DefaultLvsCareImage
}

// UpdateCondition updates condition in cluster conditions using giving condition
// adds condition if not existed
func UpdateCondition(conditions []ClusterCondition, condition ClusterCondition) []ClusterCondition {
	if conditions == nil {
		conditions = make([]ClusterCondition, 0)
	}
	hasCondition := false
	for i, cond := range conditions {
		if cond.Type == condition.Type {
			hasCondition = true
			if cond.Reason != condition.Reason || cond.Status != condition.Status || cond.Message != condition.Message {
				conditions[i] = condition
			}
		}
	}
	if !hasCondition {
		conditions = append(conditions, condition)
	}
	return conditions
}

// UpdateCommandCondition updates condition in cluster conditions using giving condition, append only
func UpdateCommandCondition(cmdConditions []CommandCondition, cmdCondition CommandCondition) []CommandCondition {
	if cmdConditions == nil {
		cmdConditions = make([]CommandCondition, 0)
	}
	cmdConditions = append(cmdConditions, cmdCondition)
	return cmdConditions
}
