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
*/

package rootfs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/env"
	"github.com/labring/sealos/pkg/exec"
	"github.com/labring/sealos/pkg/filesystem"
	"github.com/labring/sealos/pkg/ssh"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	executils "github.com/labring/sealos/pkg/utils/exec"
	"github.com/labring/sealos/pkg/utils/file"
	"github.com/labring/sealos/pkg/utils/hash"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/maps"
	stringsutil "github.com/labring/sealos/pkg/utils/strings"
)

type defaultRootfs struct {
	mounts        []v2.MountImage
	hostArchs     map[string]string
	execerFactory func(cluster *v2.Cluster) (exec.Interface, error)
	copyDirFn     func(execer exec.Interface, host, src, dst string, filter func(fs.DirEntry) bool) error
}

func (f *defaultRootfs) MountRootfs(cluster *v2.Cluster, hosts []string) error {
	return f.mountRootfs(cluster, hosts)
}

func (f *defaultRootfs) UnMountRootfs(cluster *v2.Cluster, hosts []string) error {
	return f.unmountRootfs(cluster, hosts)
}

func (f *defaultRootfs) getExecer(cluster *v2.Cluster) (exec.Interface, error) {
	if f.execerFactory != nil {
		return f.execerFactory(cluster)
	}
	sshClient := ssh.NewCacheClientFromCluster(cluster, true)
	return exec.New(sshClient)
}

func (f *defaultRootfs) resolveHostArchs(execer exec.Interface, ipList []string) (map[string]string, error) {
	resolved := make(map[string]string, len(ipList))
	var missing []string
	for _, ip := range ipList {
		if arch, ok := f.hostArchs[ip]; ok && arch != "" {
			resolved[ip] = v2.NormalizeArch(arch)
			continue
		}
		missing = append(missing, ip)
	}
	if len(missing) > 0 {
		detected, _, err := exec.DetectHostsArch(execer, missing)
		if err != nil {
			return nil, err
		}
		for host, arch := range detected {
			resolved[host] = arch
		}
	}
	return resolved, nil
}

func (f *defaultRootfs) mountRootfs(cluster *v2.Cluster, ipList []string) error {
	if len(ipList) == 0 {
		return nil
	}
	pathResolver := constants.NewPathResolver(cluster.Name)
	target := pathResolver.RootFSPath()
	ctx := context.Background()
	eg, _ := errgroup.WithContext(ctx)
	envProcessor := env.NewEnvProcessor(cluster)
	// TODO: remove this when rendering on client side is GA
	for _, mount := range f.mounts {
		src := mount
		eg.Go(func() error {
			if !file.IsExist(src.MountPoint) {
				logger.Debug("Image %s not exist, render env continue", src.ImageName)
				return nil
			}
			// TODO: if we are planing to support rendering templates for each host,
			// then move this rendering process before ssh.CopyDir and do it one by one.
			envs := v2.MergeEnvWithBuiltinKeys(src.Env, src)
			err := renderTemplatesWithEnv(src.MountPoint, ipList, envProcessor, envs)
			if err != nil {
				return fmt.Errorf("failed to render env: %w", err)
			}
			dirs, err := file.StatDir(src.MountPoint, true)
			if err != nil {
				return fmt.Errorf("failed to stat files: %w", err)
			}
			if len(dirs) != 0 {
				_, err = executils.RunBashCmd(fmt.Sprintf(constants.DefaultChmodBash, src.MountPoint))
				if err != nil {
					return fmt.Errorf("run chmod to rootfs failed: %w", err)
				}
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return err
	}

	execer, err := f.getExecer(cluster)
	if err != nil {
		return err
	}

	// Verify cluster has at least one rootfs image.
	fallbackRootfs := cluster.GetRootfsImage()
	if fallbackRootfs == nil {
		return errors.New("cannot mount a cluster without rootfs, this is an unexpected bug")
	}
	hasRootfsInMounts := false
	hasHostMountInMounts := false
	hasAppInMounts := false
	for i := range f.mounts {
		if f.mounts[i].IsRootFs() {
			hasRootfsInMounts = true
			hasHostMountInMounts = true
		} else if f.mounts[i].IsPatch() {
			hasHostMountInMounts = true
		} else if f.mounts[i].IsApplication() {
			hasAppInMounts = true
		}
	}

	master0 := cluster.GetMaster0IPAndPort()
	var hostsToResolve []string
	if hasHostMountInMounts {
		hostsToResolve = append(hostsToResolve, ipList...)
	}
	if hasAppInMounts && master0 != "" {
		foundMaster0 := false
		for _, h := range hostsToResolve {
			if h == master0 {
				foundMaster0 = true
				break
			}
		}
		if !foundMaster0 {
			hostsToResolve = append(hostsToResolve, master0)
		}
	}

	hostArchMap, err := f.resolveHostArchs(execer, hostsToResolve)
	if err != nil {
		return err
	}

	notRegistryDirFilter := func(entry fs.DirEntry) bool { return !constants.IsRegistryDir(entry) }

	copyDir := f.copyDirFn
	if copyDir == nil {
		copyDir = func(ex exec.Interface, host, src, dst string, filter func(fs.DirEntry) bool) error {
			return ssh.CopyDir(ex, host, src, dst, filter)
		}
	}

	copyFn := func(m v2.MountImage, targetHost, targetDir string) error {
		logger.Debug("send mount image, target: %s, image: %s, arch: %s, type: %s", targetHost, m.ImageName, m.Arch, m.Type)
		if err := copyDir(execer, targetHost, m.MountPoint, targetDir, notRegistryDirFilter); err != nil {
			logger.Error("error occur while sending mount image %s: %v", m.Name, err)
			return err
		}
		return nil
	}

	localSealctlPath := findLocalSealctl()

	if hasHostMountInMounts {
		for idx := range ipList {
			ip := ipList[idx]
			hostArch := hostArchMap[ip]
			eg.Go(func() error {
				var renderingRequired bool
				var matchedRootfs bool
				for i := range f.mounts {
					m := f.mounts[i]
					if (m.IsRootFs() || m.IsPatch()) && m.MatchesArch(hostArch) {
						if m.IsRootFs() {
							matchedRootfs = true
						}
						renderingRequired = true
						// contents in rootfs/patch type images cannot be replicated asynchronously
						if err := copyFn(m, ip, target); err != nil {
							return err
						}
					}
				}
				if hasRootfsInMounts && !matchedRootfs {
					return fmt.Errorf("no rootfs mount matches architecture %q for host %s", hostArch, ip)
				}
				if !renderingRequired {
					return nil
				}
				hostRootfs := cluster.GetRootfsImageByArch(hostArch)
				if hostRootfs == nil {
					hostRootfs = fallbackRootfs
				}
				rootfsEnvs := v2.MergeEnvWithBuiltinKeys(hostRootfs.Env, *hostRootfs)
				envs := envProcessor.Getenv(ip)
				envs = maps.Merge(rootfsEnvs, envs)
				envs[v2.ImageRunModeEnvSysKey] = strings.Join(cluster.GetRolesByIP(ip), ",")
				if err := syncSealctlToRootfsWithArch(execer, ip, hostArch, localSealctlPath, pathResolver.RootFSSealctlPath()); err != nil {
					logger.Warn("failed to sync sealctl to %s: %v", ip, err)
				}
				renderCommand := getRenderCommand(pathResolver.RootFSSealctlPath(), target)

				return execer.CmdAsync(ip, stringsutil.RenderShellWithEnv(renderCommand, envs))
			})
		}
		if err := eg.Wait(); err != nil {
			return err
		}
	}

	eg, _ = errgroup.WithContext(ctx)
	master0Arch := hostArchMap[master0]
	selectedApps := v2.SelectAppMountsForArch(f.mounts, master0Arch)
	for idx := range selectedApps {
		mountInfo := selectedApps[idx]
		eg.Go(func() error {
			targetDir := constants.GetAppWorkDir(cluster.Name, mountInfo.Name)
			if err := copyFn(mountInfo, master0, targetDir); err != nil {
				return err
			}
			if err := syncSealctlToRootfsWithArch(execer, master0, master0Arch, localSealctlPath, pathResolver.RootFSSealctlPath()); err != nil {
				logger.Warn("failed to sync sealctl to %s: %v", master0, err)
			}
			renderCommand := getRenderCommand(pathResolver.RootFSSealctlPath(), targetDir)
			return execer.CmdAsync(master0, stringsutil.RenderShellWithEnv(renderCommand, mountInfo.Env))
		})
	}
	return eg.Wait()
}

func getRenderCommand(binary string, target string) string {
	// skip if sealctl doesn't has subcommand render
	return fmt.Sprintf("%s render --debug=%v --clear %s >/dev/null 2>&1 || true", binary,
		logger.IsDebugMode(),
		strings.Join([]string{
			filepath.Join(target, constants.EtcDirName),
			filepath.Join(target, constants.ScriptsDirName),
			filepath.Join(target, constants.ManifestsDirName),
		}, " "))
}

// SyncLocalSealctl copies the local sealctl into an existing rootfs when available
// and compatible with the target architecture. Missing local binaries are skipped.
func SyncLocalSealctl(execer exec.Interface, host, remoteSealctlPath string) error {
	return syncSealctlToRootfs(execer, host, findLocalSealctl(), remoteSealctlPath)
}

func findLocalSealctl() string {
	if runtime.GOOS != "linux" {
		return ""
	}

	var candidates []string
	if path := os.Getenv("SEALOS_SEALCTL_PATH"); path != "" {
		candidates = append(candidates, path)
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "sealctl"))
	}
	if path, err := osexec.LookPath("sealctl"); err == nil {
		candidates = append(candidates, path)
	}
	candidates = append(candidates, "/tmp/sealctl")

	for _, candidate := range candidates {
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0111 != 0
}

func syncSealctlToRootfs(execer exec.Interface, host, localSealctlPath, remoteSealctlPath string) error {
	return syncSealctlToRootfsWithArch(execer, host, "", localSealctlPath, remoteSealctlPath)
}

func syncSealctlToRootfsWithArch(execer exec.Interface, host, hostArch, localSealctlPath, remoteSealctlPath string) error {
	if localSealctlPath == "" {
		return nil
	}
	if hostArch != "" {
		if v2.NormalizeArch(hostArch) != runtime.GOARCH {
			return nil
		}
	} else if !isRemoteArchCompatible(execer, host) {
		return nil
	}
	if isRemoteSealctlCurrent(execer, host, localSealctlPath, remoteSealctlPath) {
		return nil
	}

	tmpPath := remoteSealctlPath + ".new"
	if err := execer.Copy(host, localSealctlPath, tmpPath); err != nil {
		return err
	}
	return execer.CmdAsync(host, fmt.Sprintf("install -m 0755 %s %s && rm -f %s",
		shellQuote(tmpPath),
		shellQuote(remoteSealctlPath),
		shellQuote(tmpPath),
	))
}

func isRemoteSealctlCurrent(execer exec.Interface, host, localSealctlPath, remoteSealctlPath string) bool {
	localDigest := hash.FileDigest(localSealctlPath)
	if localDigest == "" {
		return false
	}
	output, err := execer.Cmd(host, fmt.Sprintf("if [ -f %s ]; then sha256sum %s | cut -d' ' -f1; fi",
		shellQuote(remoteSealctlPath),
		shellQuote(remoteSealctlPath),
	))
	if err != nil {
		logger.Debug("failed to get remote sealctl digest on host %s: %v", host, err)
		return false
	}
	return strings.TrimSpace(string(output)) == localDigest
}

func isRemoteArchCompatible(execer exec.Interface, host string) bool {
	output, err := execer.Cmd(host, "uname -m")
	if err != nil {
		logger.Debug("failed to detect remote arch on host %s: %v", host, err)
		return false
	}
	return v2.NormalizeArch(string(output)) == runtime.GOARCH
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (f *defaultRootfs) unmountRootfs(cluster *v2.Cluster, ipList []string) error {
	clusterRootfsDir := constants.NewPathResolver(cluster.Name).Root()
	rmRootfs := fmt.Sprintf("rm -rf %s", clusterRootfsDir)
	deleteHomeDirCmd := fmt.Sprintf("rm -rf %s", constants.ClusterDir(cluster.Name))
	eg, _ := errgroup.WithContext(context.Background())
	sshClient := ssh.NewCacheClientFromCluster(cluster, true)
	execer, err := exec.New(sshClient)
	if err != nil {
		return err
	}

	for _, IP := range ipList {
		ip := IP
		eg.Go(func() error {
			return execer.CmdAsync(ip, rmRootfs, deleteHomeDirCmd)
		})
	}
	return eg.Wait()
}

func renderTemplatesWithEnv(mountDir string, ipList []string, p env.Interface, envs map[string]string) error {
	// currently only render once
	return p.RenderAll(ipList[0], mountDir, envs)
}

func newDefaultRootfs(mounts []v2.MountImage, hostArchs map[string]string) (filesystem.Mounter, error) {
	return &defaultRootfs{mounts: mounts, hostArchs: hostArchs}, nil
}

// NewRootfsMounter :according to the Metadata file content to determine what kind of Filesystem will be load.
func NewRootfsMounter(images []v2.MountImage) (filesystem.Mounter, error) {
	return newDefaultRootfs(images, nil)
}

// NewRootfsMounterWithArchs creates a rootfs mounter reusing pre-detected host architectures.
func NewRootfsMounterWithArchs(images []v2.MountImage, hostArchs map[string]string) (filesystem.Mounter, error) {
	return newDefaultRootfs(images, hostArchs)
}
