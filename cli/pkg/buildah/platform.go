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

package buildah

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/containers/buildah/util"
	"github.com/containers/common/libimage"
	"github.com/containers/image/v5/image"
	"github.com/containers/image/v5/manifest"
	imagestorage "github.com/containers/image/v5/storage"
	"github.com/containers/image/v5/transports"
	"github.com/containers/image/v5/transports/alltransports"
	"github.com/containers/image/v5/types"
	"github.com/containers/storage"
	"github.com/opencontainers/go-digest"
	ociv1 "github.com/opencontainers/image-spec/specs-go/v1"

	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"github.com/labring/sealos/pkg/utils/logger"
)

// PlatformImageResolver resolves a logical image reference (such as a multi-arch
// tag) to an immutable platform-specific digest reference (<repo>@sha256:...) so
// multiple architectures of the same tag can coexist in local containers/storage
// without overwriting each other.
type PlatformImageResolver interface {
	ResolveImageForPlatform(imageName string, pf ociv1.Platform) (string, error)
}

var _ PlatformImageResolver = (*realImpl)(nil)

func normalizePlatform(pf ociv1.Platform) ociv1.Platform {
	if pf.OS == "" {
		pf.OS = "linux"
	} else {
		pf.OS = strings.ToLower(strings.TrimSpace(pf.OS))
	}
	pf.Architecture = v2.NormalizeArch(pf.Architecture)
	pf.Variant = strings.ToLower(strings.TrimSpace(pf.Variant))
	return pf
}

func platformMatches(candidate, target ociv1.Platform) bool {
	cOS := strings.ToLower(strings.TrimSpace(candidate.OS))
	cArch := v2.NormalizeArch(candidate.Architecture)
	cVar := strings.ToLower(strings.TrimSpace(candidate.Variant))
	if cOS == "" || cArch == "" || cOS == "unknown" || cArch == "unknown" {
		return false
	}
	if cOS != target.OS || cArch != target.Architecture {
		return false
	}
	if target.Variant != "" && cVar != "" && cVar != target.Variant {
		return false
	}
	return true
}

// imageRefWithDigest rewrites an image reference (with optional tag or digest)
// into a repository@digest reference while preserving any registry host/port.
func imageRefWithDigest(imageName string, d digest.Digest) string {
	ref := strings.TrimSpace(imageName)
	if idx := strings.Index(ref, "@"); idx >= 0 {
		ref = ref[:idx]
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		ref = ref[:lastColon]
	}
	return fmt.Sprintf("%s@%s", ref, d.String())
}

// selectDigestFromManifestList selects the child manifest digest matching target
// platform from a Docker Manifest List or OCI Image Index blob.
func selectDigestFromManifestList(rawManifest []byte, manifestType string, pf ociv1.Platform) (digest.Digest, []string, error) {
	target := normalizePlatform(pf)
	if _, err := manifest.ListFromBlob(rawManifest, manifestType); err != nil {
		return "", nil, fmt.Errorf("parsing manifest list (%s): %w", manifestType, err)
	}
	var idx ociv1.Index
	if err := json.Unmarshal(rawManifest, &idx); err != nil {
		return "", nil, fmt.Errorf("unmarshaling manifest list (%s): %w", manifestType, err)
	}
	availableSet := make(map[string]struct{})
	var matched digest.Digest
	for _, desc := range idx.Manifests {
		if desc.Platform == nil {
			continue
		}
		cand := ociv1.Platform{
			OS:           desc.Platform.OS,
			Architecture: desc.Platform.Architecture,
			Variant:      desc.Platform.Variant,
		}
		if cand.OS != "" && cand.Architecture != "" && cand.OS != "unknown" && cand.Architecture != "unknown" {
			label := fmt.Sprintf("%s/%s", strings.ToLower(cand.OS), v2.NormalizeArch(cand.Architecture))
			if cand.Variant != "" {
				label += "/" + cand.Variant
			}
			availableSet[label] = struct{}{}
		}
		if matched == "" && platformMatches(cand, target) {
			matched = desc.Digest
		}
	}
	available := make([]string, 0, len(availableSet))
	for p := range availableSet {
		available = append(available, p)
	}
	sort.Strings(available)
	if matched != "" {
		return matched, available, nil
	}
	return "", available, fmt.Errorf("missing platform %s/%s (available: %s)", target.OS, target.Architecture, strings.Join(available, ", "))
}

func cloneSystemContextForPlatform(base *types.SystemContext, pf ociv1.Platform) *types.SystemContext {
	var sc types.SystemContext
	if base != nil {
		sc = *base
	}
	sc.OSChoice = pf.OS
	sc.ArchitectureChoice = pf.Architecture
	sc.VariantChoice = pf.Variant
	return &sc
}

// ResolveImageForPlatform resolves imageName for pf into an architecture-specific
// digest reference (<repo>@sha256:...) when backed by a multi-arch manifest list
// or remote image, and safely falls back to a matching local image for offline use.
func (impl *realImpl) ResolveImageForPlatform(imageName string, pf ociv1.Platform) (string, error) {
	target := normalizePlatform(pf)
	ctx := getContext()
	sc := cloneSystemContextForPlatform(impl.systemContext, target)

	// 1. Check local manifest list in containers/storage (supports offline multi-arch).
	if impl.runtime != nil && impl.runtime.Runtime != nil {
		manifestList, err := impl.runtime.LookupManifestList(imageName)
		if err == nil {
			schema2List, inspectErr := manifestList.Inspect()
			if inspectErr == nil {
				available := make([]string, 0, len(schema2List.Manifests))
				for _, m := range schema2List.Manifests {
					cand := ociv1.Platform{
						OS:           m.Platform.OS,
						Architecture: m.Platform.Architecture,
						Variant:      m.Platform.Variant,
					}
					if cand.OS != "" && cand.Architecture != "" && cand.OS != "unknown" && cand.Architecture != "unknown" {
						available = append(available, fmt.Sprintf("%s/%s", strings.ToLower(cand.OS), v2.NormalizeArch(cand.Architecture)))
					}
					if platformMatches(cand, target) {
						return imageRefWithDigest(imageName, m.Digest), nil
					}
				}
				sort.Strings(available)
				return "", fmt.Errorf("local manifest list %q is missing platform %s/%s (available: %s)",
					imageName, target.OS, target.Architecture, strings.Join(available, ", "))
			}
		} else if !errors.Is(err, storage.ErrImageUnknown) && !errors.Is(err, libimage.ErrNotAManifestList) {
			logger.Debug("lookup local manifest list %q failed: %v", imageName, err)
		}
	}

	// 2. Inspect remote manifest / index to extract exact per-arch digest.
	remoteRef, remoteErr := impl.resolveRemoteImageForPlatform(ctx, sc, imageName, target)
	if remoteErr == nil {
		return remoteRef, nil
	}
	// If the remote registry explicitly answered with a manifest/list that does NOT
	// contain the requested architecture, fail immediately with that clear error.
	var missingErr *platformNotFoundError
	if errors.As(remoteErr, &missingErr) {
		return "", remoteErr
	}

	// 3. Offline / local-only fallback: reuse local storage image if architecture matches.
	localInfo, localErr := openImage(ctx, sc, impl.store, imagestorage.Transport, imageName)
	if localErr == nil && localInfo != nil && localInfo.OCIv1 != nil {
		localArch := v2.NormalizeArch(localInfo.OCIv1.Architecture)
		if localArch == "" || localArch == target.Architecture {
			return imageName, nil
		}
		return "", fmt.Errorf("image %q is missing platform %s/%s (local image architecture is %s; remote lookup failed: %v)",
			imageName, target.OS, target.Architecture, localArch, remoteErr)
	}

	return "", fmt.Errorf("failed to resolve image %q for %s/%s: %w", imageName, target.OS, target.Architecture, remoteErr)
}

type platformNotFoundError struct {
	msg string
}

func (e *platformNotFoundError) Error() string {
	return e.msg
}

func parseFallbackRemoteReference(imageName string) (types.ImageReference, error) {
	trimmed := strings.TrimSpace(imageName)
	if alltransports.TransportFromImageName(trimmed) != nil {
		return alltransports.ParseImageName(trimmed)
	}
	return alltransports.ParseImageName(FormatReferenceWithTransportName(TransportDocker, trimmed))
}

func (impl *realImpl) resolveRemoteImageForPlatform(ctx context.Context, sc *types.SystemContext, imageName string, target ociv1.Platform) (string, error) {
	refs, err := util.ResolveNameToReferences(impl.store, sc, imageName)
	if err != nil {
		logger.Debug("error resolving reference %q: %v", imageName, err)
	}
	if len(refs) == 0 {
		if ref, parseErr := parseFallbackRemoteReference(imageName); parseErr == nil {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return "", fmt.Errorf("unable to parse remote reference for %q", imageName)
	}

	var lastErr error
	for _, ref := range refs {
		logger.Debug("resolving platform %s/%s from remote reference %q", target.OS, target.Architecture, transports.ImageName(ref))
		src, err := ref.NewImageSource(ctx, sc)
		if err != nil {
			lastErr = err
			continue
		}
		resolved, resErr := resolveFromImageSource(ctx, sc, src, imageName, target)
		_ = src.Close()
		if resErr == nil {
			return resolved, nil
		}
		var missingErr *platformNotFoundError
		if errors.As(resErr, &missingErr) {
			return "", resErr
		}
		lastErr = resErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no remote image source matched %q", imageName)
	}
	return "", lastErr
}

func resolveFromImageSource(ctx context.Context, sc *types.SystemContext, src types.ImageSource, imageName string, target ociv1.Platform) (string, error) {
	rawManifest, manifestType, err := src.GetManifest(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("fetching manifest for %q: %w", imageName, err)
	}

	if manifest.MIMETypeIsMultiImage(manifestType) {
		d, available, selErr := selectDigestFromManifestList(rawManifest, manifestType, target)
		if selErr != nil {
			return "", &platformNotFoundError{
				msg: fmt.Errorf("image %q does not provide platform %s/%s (available: %s)",
					imageName, target.OS, target.Architecture, strings.Join(available, ", ")).Error(),
			}
		}
		return imageRefWithDigest(imageName, d), nil
	}

	// Single-arch remote manifest: verify its platform matches target.
	img, err := image.FromUnparsedImage(ctx, sc, image.UnparsedInstance(src, nil))
	if err != nil {
		return "", fmt.Errorf("reading single-arch image %q: %w", imageName, err)
	}
	cfg, err := img.OCIConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("reading OCI config for %q: %w", imageName, err)
	}
	cand := ociv1.Platform{
		OS:           cfg.OS,
		Architecture: cfg.Architecture,
		Variant:      cfg.Variant,
	}
	if !platformMatches(cand, target) {
		return "", &platformNotFoundError{
			msg: fmt.Errorf("image %q only supports platform %s/%s, missing required platform %s/%s",
				imageName, strings.ToLower(cfg.OS), v2.NormalizeArch(cfg.Architecture), target.OS, target.Architecture).Error(),
		}
	}
	d, err := manifest.Digest(rawManifest)
	if err != nil {
		return imageName, nil
	}
	return imageRefWithDigest(imageName, d), nil
}
