// Copyright © 2026 sealos-k8s contributors.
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

package registry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/labring/sealos/pkg/sreg/registry/handler"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/logger"
)

// localRegistryInitMu serializes handler.New calls because distribution/v3
// configures a global default logger inside handler.New.
var localRegistryInitMu sync.Mutex

type platformImageEntry struct {
	platform  v1.Platform
	digest    v1.Hash
	mediaType types.MediaType
	img       v1.Image
}

func startLocalRegistry(ctx context.Context, rootDir string) (string, func(), error) {
	cfg, err := handler.NewConfig(rootDir, 0)
	if err != nil {
		return "", nil, fmt.Errorf("creating local registry config for %s: %w", rootDir, err)
	}
	cfg.Log.AccessLog.Disabled = true

	localRegistryInitMu.Lock()
	srv, err := handler.New(ctx, cfg)
	localRegistryInitMu.Unlock()
	if err != nil {
		return "", nil, fmt.Errorf("initializing local registry server for %s: %w", rootDir, err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("listening for local registry server: %w", err)
	}

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Debug("local temporary registry server stopped: %v", serveErr)
		}
	}()

	closeFn := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		<-doneCh
	}
	return ln.Addr().String(), closeFn, nil
}

func newInsecureRemoteTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := base.Clone()
		cloned.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // local/offline registry sync
		return cloned
	}
	return &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // local/offline registry sync
	}
}

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var terr *transport.Error
	if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "manifest_unknown") ||
		strings.Contains(msg, "name_unknown") ||
		strings.Contains(msg, "manifest unknown")
}

func platformKey(pf v1.Platform) string {
	osName := strings.ToLower(strings.TrimSpace(pf.OS))
	if osName == "" {
		osName = "linux"
	}
	arch := v2.NormalizeArch(pf.Architecture)
	variant := strings.ToLower(strings.TrimSpace(pf.Variant))
	if variant != "" {
		return fmt.Sprintf("%s/%s/%s", osName, arch, variant)
	}
	return fmt.Sprintf("%s/%s", osName, arch)
}

func normalizeV1Platform(pf v1.Platform) v1.Platform {
	osName := strings.ToLower(strings.TrimSpace(pf.OS))
	if osName == "" {
		osName = "linux"
	}
	return v1.Platform{
		OS:           osName,
		Architecture: v2.NormalizeArch(pf.Architecture),
		Variant:      strings.ToLower(strings.TrimSpace(pf.Variant)),
	}
}

func extractPlatformImages(desc *remote.Descriptor) ([]platformImageEntry, error) {
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, fmt.Errorf("reading image index: %w", err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			return nil, fmt.Errorf("reading index manifest: %w", err)
		}
		entries := make([]platformImageEntry, 0, len(im.Manifests))
		for _, m := range im.Manifests {
			if m.MediaType.IsIndex() || m.Platform == nil ||
				strings.EqualFold(m.Platform.OS, "unknown") || strings.EqualFold(m.Platform.Architecture, "unknown") {
				continue
			}
			childImg, err := idx.Image(m.Digest)
			if err != nil {
				return nil, fmt.Errorf("loading child image %s from index: %w", m.Digest, err)
			}
			var pf v1.Platform
			if m.Platform.Architecture != "" {
				pf = normalizeV1Platform(*m.Platform)
			} else {
				cfg, cfgErr := childImg.ConfigFile()
				if cfgErr != nil {
					return nil, fmt.Errorf("reading config for child image %s: %w", m.Digest, cfgErr)
				}
				pf = normalizeV1Platform(v1.Platform{
					OS:           cfg.OS,
					Architecture: cfg.Architecture,
					Variant:      cfg.Variant,
				})
			}
			mt := m.MediaType
			if mt == "" {
				mt, _ = childImg.MediaType()
			}
			entries = append(entries, platformImageEntry{
				platform:  pf,
				digest:    m.Digest,
				mediaType: mt,
				img:       childImg,
			})
		}
		return entries, nil
	}

	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("reading single-arch image: %w", err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("reading image config: %w", err)
	}
	pf := v1.Platform{
		OS:           cfg.OS,
		Architecture: cfg.Architecture,
		Variant:      cfg.Variant,
	}
	if pf.Architecture == "" && desc.Platform != nil {
		pf = *desc.Platform
	}
	pf = normalizeV1Platform(pf)
	d, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("computing image digest: %w", err)
	}
	mt, err := img.MediaType()
	if err != nil {
		mt = desc.MediaType
	}
	return []platformImageEntry{{
		platform:  pf,
		digest:    d,
		mediaType: mt,
		img:       img,
	}}, nil
}

func selectIndexMediaType(entries []platformImageEntry) types.MediaType {
	for _, entry := range entries {
		if entry.mediaType == types.OCIManifestSchema1 || strings.Contains(string(entry.mediaType), "vnd.oci.") {
			return types.OCIImageIndex
		}
	}
	return types.DockerManifestList
}

func entriesMatchExact(existing []platformImageEntry, merged map[string]platformImageEntry) bool {
	if len(existing) != len(merged) {
		return false
	}
	for _, e := range existing {
		m, ok := merged[platformKey(e.platform)]
		if !ok || m.digest != e.digest {
			return false
		}
	}
	return true
}

func mergeTag(srcTagRef, dstTagRef name.Tag, opts []remote.Option) error {
	srcDesc, err := remote.Get(srcTagRef, opts...)
	if err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return fmt.Errorf("fetching source tag %s: %w", srcTagRef.String(), err)
	}

	dstDesc, err := remote.Get(dstTagRef, opts...)
	if err != nil {
		if !isNotFoundError(err) {
			return fmt.Errorf("inspecting destination tag %s: %w", dstTagRef.String(), err)
		}
		// Tag does not exist yet on destination; push as-is (preserving single-arch images).
		if srcDesc.MediaType.IsIndex() {
			idx, idxErr := srcDesc.ImageIndex()
			if idxErr != nil {
				return fmt.Errorf("reading source index %s: %w", srcTagRef.String(), idxErr)
			}
			return remote.WriteIndex(dstTagRef, idx, opts...)
		}
		img, imgErr := srcDesc.Image()
		if imgErr != nil {
			return fmt.Errorf("reading source image %s: %w", srcTagRef.String(), imgErr)
		}
		return remote.Write(dstTagRef, img, opts...)
	}

	if dstDesc.Digest == srcDesc.Digest {
		return nil
	}

	existingEntries, err := extractPlatformImages(dstDesc)
	if err != nil {
		return fmt.Errorf("extracting destination platforms for %s: %w", dstTagRef.String(), err)
	}
	incomingEntries, err := extractPlatformImages(srcDesc)
	if err != nil {
		return fmt.Errorf("extracting source platforms for %s: %w", srcTagRef.String(), err)
	}

	merged := make(map[string]platformImageEntry, len(existingEntries)+len(incomingEntries))
	for _, entry := range existingEntries {
		merged[platformKey(entry.platform)] = entry
	}
	for _, entry := range incomingEntries {
		merged[platformKey(entry.platform)] = entry
	}

	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	if len(keys) == 0 {
		return nil
	}
	if len(keys) == 1 {
		single := merged[keys[0]]
		if !dstDesc.MediaType.IsIndex() && single.digest == dstDesc.Digest {
			return nil
		}
		return remote.Write(dstTagRef, single.img, opts...)
	}

	if dstDesc.MediaType.IsIndex() && entriesMatchExact(existingEntries, merged) {
		return nil
	}

	ordered := make([]platformImageEntry, 0, len(keys))
	for _, k := range keys {
		ordered = append(ordered, merged[k])
	}

	indexMediaType := selectIndexMediaType(ordered)
	base := mutate.IndexMediaType(empty.Index, indexMediaType)
	addendums := make([]mutate.IndexAddendum, 0, len(ordered))
	for _, entry := range ordered {
		pf := entry.platform
		addendums = append(addendums, mutate.IndexAddendum{
			Add: entry.img,
			Descriptor: v1.Descriptor{
				MediaType: entry.mediaType,
				Platform:  &pf,
			},
		})
	}
	combined := mutate.AppendManifests(base, addendums...)
	return remote.WriteIndex(dstTagRef, combined, opts...)
}

// mergeRegistryInto merges all repositories and tags from srcAddr into dstAddr.
// When the same repo:tag exists in both registries for different platforms, it
// creates or updates a multi-arch Manifest List / OCI Image Index containing all platforms.
func mergeRegistryInto(ctx context.Context, srcAddr, dstAddr string) error {
	tr := newInsecureRemoteTransport()
	defer tr.CloseIdleConnections()

	opts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithTransport(tr),
	}

	srcReg, err := name.NewRegistry(srcAddr, name.Insecure)
	if err != nil {
		return fmt.Errorf("parsing source registry %s: %w", srcAddr, err)
	}

	repos, err := remote.Catalog(ctx, srcReg, opts...)
	if err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return fmt.Errorf("listing repositories from %s: %w", srcAddr, err)
	}
	sort.Strings(repos)

	for _, repo := range repos {
		srcRepoRef, err := name.NewRepository(fmt.Sprintf("%s/%s", srcAddr, repo), name.Insecure)
		if err != nil {
			return fmt.Errorf("parsing source repository %s/%s: %w", srcAddr, repo, err)
		}
		tags, err := remote.List(srcRepoRef, opts...)
		if err != nil {
			if isNotFoundError(err) {
				continue
			}
			return fmt.Errorf("listing tags for %s: %w", repo, err)
		}
		sort.Strings(tags)

		for _, tag := range tags {
			srcTagRef, err := name.NewTag(fmt.Sprintf("%s/%s:%s", srcAddr, repo, tag), name.Insecure)
			if err != nil {
				return fmt.Errorf("parsing source tag %s:%s: %w", repo, tag, err)
			}
			dstTagRef, err := name.NewTag(fmt.Sprintf("%s/%s:%s", dstAddr, repo, tag), name.Insecure)
			if err != nil {
				return fmt.Errorf("parsing destination tag %s:%s: %w", repo, tag, err)
			}
			if err := mergeTag(srcTagRef, dstTagRef, opts); err != nil {
				return fmt.Errorf("merging %s:%s: %w", repo, tag, err)
			}
		}
	}
	return nil
}

// mergeRegistryDirsToDir merges multiple local distribution/registry directories
// into dstDir, producing standard multi-arch Manifest Lists / OCI Image Indexes
// for shared repo:tag entries while preserving single-arch entries as-is.
func mergeRegistryDirsToDir(ctx context.Context, srcDirs []string, dstDir string) error {
	dstAddr, closeDst, err := startLocalRegistry(ctx, dstDir)
	if err != nil {
		return err
	}
	defer closeDst()

	for _, srcDir := range srcDirs {
		srcAddr, closeSrc, err := startLocalRegistry(ctx, srcDir)
		if err != nil {
			return err
		}
		mergeErr := mergeRegistryInto(ctx, srcAddr, dstAddr)
		closeSrc()
		if mergeErr != nil {
			return fmt.Errorf("merging registry directory %s: %w", srcDir, mergeErr)
		}
	}
	return nil
}

func syncMergedViaHTTP(ctx context.Context, target string, localDir string) error {
	srcAddr, closeSrc, err := startLocalRegistry(ctx, localDir)
	if err != nil {
		return err
	}
	defer closeSrc()

	return mergeRegistryInto(ctx, srcAddr, target)
}
