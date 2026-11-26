# 0062: Versioned HTTP package registry

**Date:** 2026-11-26
**Status:** accepted

Intent packages can be installed from an HTTP registry by package name and
version. The registry serves static release metadata and source archives, so the
same client works with a file server or a dedicated registry service. This adds a
distribution source alongside the git and path sources in [ADR 0039](0039-package-registry-git-mvs.md).

## Manifest and commands

```toml
[dependencies]
math_lib = { registry = "https://packages.example.org/intent", version = "1.2.0" }
```

```sh
intentc pkg add math_lib --registry https://packages.example.org/intent 1.2.0
intentc pkg install
intentc pkg list
intentc pkg upgrade math_lib
intentc pkg install
intentc pkg vendor
```

The dependency key names the registry package and remains its source-language
import name. The existing resolver combines transitive minimum versions and
selects a release within the requested major. `pkg install` reuses a compatible
registry entry in `intent.lock`. `pkg upgrade` raises the manifest minimum, and
the following install resolves and pins the new version. `--major` allows a
major-version change. `pkg install --refresh` fetches the pinned archive again.

## Registry layout

- `GET <base>/packages/<name>/index.json` returns an object with a `releases`
  array. Each element has `version`, `archive_sha256`, and `tree_sha256` fields.
- `GET <base>/packages/<name>/<version>.zip` returns a ZIP archive with
  `intent.toml` at its root. The manifest's package name and version must match
  the release. Archives contain regular files and directories and exclude VCS,
  build, and vendor artifacts.
- Both checksums use the `sha256:<hex>` format. `archive_sha256` covers the
  downloaded ZIP. `tree_sha256` covers the extracted files using the sorted
  source tree hash in [ADR 0039](0039-package-registry-git-mvs.md#7-checksum-policy).

Release archives are immutable. The lock stores `source = "registry+<base>"`,
the resolved version, the archive digest in `rev`, and the tree digest in
`checksum`. Cache entries are keyed by registry URL, package name, version, and
archive digest. Build and check read verified trees from the vendor directory
or package cache without contacting the registry. `INTENT_PACKAGE_CACHE` can
point the CLI at an alternate cache directory.

The integration test serves two packages over loopback and exercises version
selection, transitive resolution, pinned installs, upgrades, and offline builds.
It also checks that a failed vendor operation preserves the existing tree and
that the compiler rejects changed vendored source.
