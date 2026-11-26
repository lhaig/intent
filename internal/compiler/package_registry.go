package compiler

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	registrySourcePrefix = "registry+"
	maxRegistryIndex     = 1 << 20
	maxRegistryArchive   = 32 << 20
	maxRegistryTree      = 128 << 20
)

var defaultRegistryClient = &http.Client{Timeout: 30 * time.Second}

type registryRelease struct {
	version  Version
	revision string
	checksum string
}

func canonicalRegistryURL(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("registry %q must be an HTTP(S) base URL without credentials, query, or fragment", value)
	}
	u.Host = strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/"), nil
}

// LatestRegistryVersion returns the highest registry release allowed by the upgrade scope.
func LatestRegistryVersion(base, name string, minimum Version, allowMajor bool) (Version, bool, error) {
	releases, err := listRegistryReleases(defaultRegistryClient, base, name)
	if err != nil {
		return Version{}, false, err
	}
	release, found := latestRegistryRelease(releases, minimum, allowMajor)
	return release.version, found, nil
}

func latestRegistryRelease(releases []registryRelease, minimum Version, allowMajor bool) (registryRelease, bool) {
	var chosen registryRelease
	found := false
	for _, release := range releases {
		if (!allowMajor && release.version.Major != minimum.Major) || release.version.Compare(minimum) < 0 {
			continue
		}
		if !found || release.version.Compare(chosen.version) > 0 {
			chosen, found = release, true
		}
	}
	return chosen, found
}

func listRegistryReleases(client *http.Client, base, name string) ([]registryRelease, error) {
	data, err := getRegistryResource(client, base, name, "index.json", maxRegistryIndex)
	if err != nil {
		return nil, err
	}
	var index struct {
		Releases []struct {
			Version string `json:"version"`
			Archive string `json:"archive_sha256"`
			Tree    string `json:"tree_sha256"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("decode registry index for %s: %w", name, err)
	}
	releases := make([]registryRelease, 0, len(index.Releases))
	seen := make(map[Version]bool, len(index.Releases))
	for _, entry := range index.Releases {
		version, err := ParseVersion(entry.Version)
		if err != nil || version.String() != entry.Version || seen[version] {
			return nil, fmt.Errorf("invalid or duplicate release version %q in registry index for %s", entry.Version, name)
		}
		archive, archiveErr := ParseChecksum(entry.Archive)
		tree, treeErr := ParseChecksum(entry.Tree)
		if err := errors.Join(archiveErr, treeErr); err != nil {
			return nil, fmt.Errorf("invalid checksums for %s@%s: %w", name, version, err)
		}
		seen[version] = true
		releases = append(releases, registryRelease{version, hex.EncodeToString(archive), FormatChecksum(tree)})
	}
	return releases, nil
}

func getRegistryResource(client *http.Client, base, name, file string, limit int64) ([]byte, error) {
	if err := validateName(name, "package"); err != nil {
		return nil, err
	}
	base, err := canonicalRegistryURL(base)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(base, "packages", name, file)
	if err != nil {
		return nil, err
	}
	resp, err := client.Get(endpoint)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: HTTP %d", endpoint, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", endpoint, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("registry response %s exceeds %d bytes", endpoint, limit)
	}
	return data, nil
}

// RegistryCachePath keys a tree by registry, package, version, and archive digest.
func (c *PackageCache) RegistryCachePath(base, name string, version Version, revision string) (string, error) {
	base, err := canonicalRegistryURL(base)
	if err != nil {
		return "", err
	}
	if err := validateName(name, "package"); err != nil {
		return "", err
	}
	if _, err := ParseChecksum("sha256:" + revision); err != nil {
		return "", fmt.Errorf("invalid registry revision for %s: %w", name, err)
	}
	registryKey := sha256.Sum256([]byte(base))
	return filepath.Join(c.CacheDir, "registry", hex.EncodeToString(registryKey[:]), name, version.String()+"@"+strings.ToLower(revision)), nil
}

func (c *PackageCache) registryEntryDir(p LockedPackage) (string, error) {
	base, ok := strings.CutPrefix(p.Source, registrySourcePrefix)
	if !ok {
		return "", fmt.Errorf("package %s is not from a registry", p.Name)
	}
	return c.RegistryCachePath(base, p.Name, p.Version, p.Rev)
}

// RegistryPackageDir locates and verifies an installed registry package.
func (c *PackageCache) RegistryPackageDir(p LockedPackage) (string, error) {
	dir, err := c.registryEntryDir(p)
	if err != nil {
		return "", err
	}
	return dir, verifyRegistryTree(dir, p.Checksum)
}

// RegistryPackageChecksum returns the tree checksum of an installed release.
func (c *PackageCache) RegistryPackageChecksum(p LockedPackage) (string, error) {
	dir, err := c.registryEntryDir(p)
	if err != nil {
		return "", err
	}
	sum, err := TreeHash(dir)
	if err != nil {
		return "", err
	}
	return FormatChecksum(sum), nil
}

// RefreshRegistry clears the registry cache so a pinned release can be fetched again.
func (c *PackageCache) RefreshRegistry() error {
	return os.RemoveAll(filepath.Join(c.CacheDir, "registry"))
}

func (c *PackageCache) installRegistryRelease(client *http.Client, base, name string, release registryRelease) (string, error) {
	dest, err := c.RegistryCachePath(base, name, release.version, release.revision)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(dest); err == nil {
		return dest, verifyRegistryTree(dest, release.checksum)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	data, err := getRegistryResource(client, base, name, release.version.String()+".zip", maxRegistryArchive)
	if err != nil {
		return "", err
	}
	archiveHash := sha256.Sum256(data)
	if hex.EncodeToString(archiveHash[:]) != release.revision {
		return "", fmt.Errorf("archive checksum mismatch for %s@%s", name, release.version)
	}
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", err
	}
	work, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	if err := unpackRegistryArchive(data, work); err != nil {
		return "", err
	}
	if err := verifyRegistryTree(work, release.checksum); err != nil {
		return "", err
	}
	if err := os.Rename(work, dest); err != nil {
		// A concurrent install can win the rename with an identical verified tree.
		if verifyRegistryTree(dest, release.checksum) != nil {
			return "", err
		}
	}
	return dest, nil
}

func verifyRegistryTree(dir, checksum string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("registry package %s is not a directory", dir)
	}
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != dir && (!registrySourceName(entry.Name()) || (!entry.IsDir() && !entry.Type().IsRegular())) {
			return fmt.Errorf("unexpected entry %s in registry package", path)
		}
		return nil
	}); err != nil {
		return err
	}
	tree, err := TreeHash(dir)
	if err != nil {
		return err
	}
	if FormatChecksum(tree) != checksum {
		return fmt.Errorf("registry package checksum mismatch in %s", dir)
	}
	return nil
}

func registrySourceName(name string) bool {
	switch strings.ToLower(name) {
	case ".git", ".ds_store", "target", "node_modules", "vendor":
		return false
	}
	return true
}

func unpackRegistryArchive(data []byte, dest string) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("read registry archive: %w", err)
	}
	var remaining uint64 = maxRegistryTree
	for _, entry := range archive.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || !filepath.IsLocal(filepath.FromSlash(name)) {
			return fmt.Errorf("invalid registry archive path %q", entry.Name)
		}
		for part := range strings.SplitSeq(name, "/") {
			if !registrySourceName(part) {
				return fmt.Errorf("unexpected entry %q in registry archive", entry.Name)
			}
		}
		path := filepath.Join(dest, filepath.FromSlash(name))
		if entry.Mode().IsDir() {
			if err := os.MkdirAll(path, 0755); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > remaining {
			return fmt.Errorf("unsupported or oversized registry archive entry %q", entry.Name)
		}
		remaining -= entry.UncompressedSize64
		if err := copyRegistryEntry(entry, path); err != nil {
			return fmt.Errorf("extract %s: %w", entry.Name, err)
		}
	}
	return nil
}

func copyRegistryEntry(entry *zip.File, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	src, err := entry.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	expected := int64(entry.UncompressedSize64)
	written, copyErr := io.Copy(dst, io.LimitReader(src, expected+1))
	if copyErr == nil && written != expected {
		copyErr = fmt.Errorf("archive entry length is %d, expected %d", written, expected)
	}
	return errors.Join(copyErr, dst.Close())
}
