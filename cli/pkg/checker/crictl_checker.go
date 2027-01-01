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
- Prefer isolated /opt/sealos-cri/bin/crictl and /etc/sealos-containerd/crictl.yaml
  in CRICtlChecker without requiring modifications to host /etc/crictl.yaml.
Modified Notice (sealos-k8s, 2027-01-01):
- Derive isolated crictl config and binary paths from cluster.GetCRIConfig() and
  cluster.GetCRIBinDir() without silently falling back to host /etc/crictl.yaml,
  and shell-quote command arguments.
*/

package checker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	executils "k8s.io/utils/exec"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/exec"
	"github.com/labring/sealos/pkg/registry/helpers"
	"github.com/labring/sealos/pkg/ssh"
	"github.com/labring/sealos/pkg/template"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	exec2 "github.com/labring/sealos/pkg/utils/exec"
	fileutil "github.com/labring/sealos/pkg/utils/file"
	"github.com/labring/sealos/pkg/utils/logger"
	"github.com/labring/sealos/pkg/utils/yaml"
)

type CRICtlChecker struct {
}

type Container struct {
	Container string
	State     string
	Name      string
	Attempt   int
	PodName   string
}

type CRICtlStatus struct {
	Config              map[string]string
	ImageList           []string
	ContainerList       []Container
	RegistryPullStatus  string
	ImageShimPullStatus string
	Error               string
}

const (
	defaultIsolatedCRIConfigDir = "/etc/sealos-containerd"
	defaultIsolatedCRIBinDir    = "/opt/sealos-cri/bin"
	legacyCRICtlConfig          = "/etc/crictl.yaml"
)

func isIsolatedCRICluster(cluster *v2.Cluster) bool {
	if cluster == nil {
		return false
	}
	return cluster.GetCRIConfig() != "" || cluster.GetCRIEndpoint() != "" || cluster.GetCRIBinDir() != ""
}

func resolveCRICtlConfigPath(cluster *v2.Cluster) string {
	if cluster != nil {
		if criCfg := cluster.GetCRIConfig(); criCfg != "" {
			return filepath.Join(filepath.Dir(criCfg), "crictl.yaml")
		}
		if isIsolatedCRICluster(cluster) {
			return filepath.Join(defaultIsolatedCRIConfigDir, "crictl.yaml")
		}
	}
	return legacyCRICtlConfig
}

func resolveCRICtlBinaryPath(cluster *v2.Cluster, lookPath func(string) (string, error)) (string, error) {
	if cluster != nil {
		if binDir := cluster.GetCRIBinDir(); binDir != "" {
			candidate := filepath.Join(binDir, "crictl")
			if !fileutil.IsExist(candidate) {
				return "", fmt.Errorf("isolated crictl binary not found at %s", candidate)
			}
			return candidate, nil
		}
		if isIsolatedCRICluster(cluster) {
			candidate := filepath.Join(defaultIsolatedCRIBinDir, "crictl")
			if !fileutil.IsExist(candidate) {
				return "", fmt.Errorf("isolated crictl binary not found at %s", candidate)
			}
			return candidate, nil
		}
	}
	return lookPath("crictl")
}

func buildCRICtlCommand(crictlPath, criConfigPath string, isolated bool) string {
	cmd := shellSingleQuote(crictlPath)
	if criConfigPath != "" && (isolated || criConfigPath != legacyCRICtlConfig) {
		cmd = fmt.Sprintf("%s --config %s", cmd, shellSingleQuote(criConfigPath))
	}
	return cmd
}

func (n *CRICtlChecker) Check(cluster *v2.Cluster, phase string) error {
	if phase != PhasePost {
		return nil
	}
	status := &CRICtlStatus{}
	defer func() {
		err := n.Output(status)
		if err != nil {
			logger.Error("error output: %+v", err)
		}
	}()

	isolated := isIsolatedCRICluster(cluster)
	criShimConfig := resolveCRICtlConfigPath(cluster)
	if cfg, err := fileutil.ReadAll(criShimConfig); err != nil {
		status.Error = fmt.Errorf("read crictl config %s error: %w", criShimConfig, err).Error()
		if isolated {
			return nil
		}
	} else {
		cfgMap, _ := yaml.UnmarshalToMap(cfg)
		status.Config = map[string]string{}
		status.Config["ShimSocket"], _, _ = unstructured.NestedString(cfgMap, "image-endpoint")
		status.Config["CRISocket"], _, _ = unstructured.NestedString(cfgMap, "runtime-endpoint")
	}
	execer := executils.New()
	crictlPath, err := resolveCRICtlBinaryPath(cluster, execer.LookPath)
	if err != nil {
		status.Error = fmt.Errorf("error looking for path of crictl: %w", err).Error()
		return nil
	}
	crictlCmd := buildCRICtlCommand(crictlPath, criShimConfig, isolated)

	imageList, err := n.getCRICtlImageList(crictlCmd)
	if err != nil {
		status.Error = fmt.Errorf("error list images of crictl: %w", err).Error()
	}
	status.ImageList = imageList

	containerList, err := n.getCRICtlContainerList(crictlCmd)
	if err != nil {
		status.Error = fmt.Errorf("error ps container of crictl: %w", err).Error()
	}
	status.ContainerList = containerList

	pauseImage := ""
	for _, mountImg := range cluster.Status.Mounts {
		if (mountImg.IsRootFs() || mountImg.IsPatch()) && mountImg.MatchesArch(runtime.GOARCH) {
			if v, ok := mountImg.Env["sandboxImage"]; ok {
				pauseImage = v
				break
			}
		}
	}
	if pauseImage == "" {
		for _, mountImg := range cluster.Status.Mounts {
			if mountImg.IsRootFs() || mountImg.IsPatch() {
				if v, ok := mountImg.Env["sandboxImage"]; ok {
					pauseImage = v
					break
				}
			}
		}
	}
	sshCtx := ssh.NewCacheClientFromCluster(cluster, false)
	sshCtx, err = exec.New(sshCtx)
	if err != nil {
		return err
	}
	root := constants.NewPathResolver(cluster.Name).RootFSPath()
	regInfo := helpers.GetRegistryInfo(sshCtx, root, cluster.GetRegistryIPAndPort())

	regStatus, err := n.getRegistryStatus(crictlCmd, pauseImage, fmt.Sprintf("%s:%s", regInfo.Domain, regInfo.Port))
	if err != nil {
		status.Error = fmt.Errorf("pull registry image error: %w", err).Error()
	}
	status.RegistryPullStatus = regStatus

	shimStatus, err := n.getRegistryStatus(crictlCmd, pauseImage, "k8s.gcr.io")
	if err != nil {
		status.Error = fmt.Errorf("pull shim image error: %w", err).Error()
	}
	status.ImageShimPullStatus = shimStatus
	if status.Error == "" {
		status.Error = Nil
	}
	return nil
}

func (n *CRICtlChecker) Output(status *CRICtlStatus) error {
	tpl, isOk, err := template.TryParse(`
CRI Status
  Error: {{ .Error }}
  RegistryPullStatus: {{ .RegistryPullStatus }}
  ImageShimPullStatus: {{ .ImageShimPullStatus }}
  CRICtl ImageList:
  {{- range .ImageList }}
    - {{ . }}
  {{- end }}
  ContainerList:
  {{- range .ContainerList }}
    ContainerID: {{ .Container }}  State: {{ .State }}  Name: {{ .Name }}  Attempt: {{ .Attempt }} PodName: {{ .PodName }}
  {{- end }}
  Logger: crictl logs -f CONTAINER-ID
  Config List:
    {{- range $key,$val:= .Config }}
    {{ $key }}: {{ $val }}
    {{- end }}
`)
	if err != nil || !isOk {
		if err != nil {
			logger.Error("failed to render crictl checkers template. error: %s", err.Error())
			return err
		}
		return errors.New("convert crictl template failed")
	}
	return tpl.Execute(os.Stdout, status)
}

func NewCRICtlChecker() Interface {
	return &CRICtlChecker{}
}

func (n *CRICtlChecker) getCRICtlImageList(crictlPath string) ([]string, error) {
	imagesCmd := `%s images | grep -v "IMAGE ID" | awk '{print $1":"$2}'`
	imagesOut, err := exec2.RunBashCmd(fmt.Sprintf(imagesCmd, crictlPath))
	if err != nil {
		return nil, err
	}
	images := strings.Split(imagesOut, "\n")
	imageList := make([]string, 0)
	for _, img := range images {
		if strings.TrimSpace(img) != "" {
			imageList = append(imageList, img)
		}
	}
	return imageList, nil
}

func (n *CRICtlChecker) getCRICtlContainerList(crictlPath string) ([]Container, error) {
	type psStruct struct {
		Containers []struct {
			ID           string `json:"id"`
			PodSandboxID string `json:"podSandboxId"`
			Metadata     struct {
				Name    string
				Attempt int
			}
			Image struct {
				Image string
			}
			State       string //CONTAINER_RUNNING
			Labels      map[string]string
			Annotations map[string]string
		}
	}
	ps := &psStruct{}
	psCmd := `%s  ps -a -o json`
	psOut, err := exec2.RunBashCmd(fmt.Sprintf(psCmd, crictlPath))
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(psOut), ps)

	containerList := make([]Container, 0)

	for _, c := range ps.Containers {
		cID := c.ID[:13]
		containerList = append(containerList, Container{
			Container: cID,
			State:     c.State,
			Name:      c.Metadata.Name,
			Attempt:   c.Metadata.Attempt,
			PodName:   c.Labels["io.kubernetes.pod.name"],
		})
	}
	return containerList, nil
}

func (n *CRICtlChecker) getRegistryStatus(crictlPath string, pauseImage string, registry string) (status string, err error) {
	imageRef := fmt.Sprintf("%s/%s", registry, pauseImage)
	pullCmd := fmt.Sprintf("%s pull %s", crictlPath, shellSingleQuote(imageRef))
	regStatus, err := exec2.RunBashCmd(pullCmd)
	regStatus = strings.ReplaceAll(regStatus, "\n", "")
	if err != nil {
		status = "unknown:" + regStatus
		return
	}
	status = "ok:" + regStatus
	return
}
