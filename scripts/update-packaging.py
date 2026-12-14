#!/usr/bin/env python3
"""Pin Homebrew, Scoop, winget and nfpm to a published golab release.

Run AFTER the annotated tag's release workflow has finished and published
checksums.txt. The release workflow's `packaging` job runs this script
automatically (see .github/workflows/release.yml); running it by hand with
the same argument performs the identical pin. The script fetches that
immutable checksums file, extracts the platform digests and rewrites the
four packaging manifests, bumps remaining previous-version mentions in
packaging comments, and regenerates the install-scripts guard fixture
(publishedV<version> + nextVersion) in internal/update/install_scripts_test.go
from the same published file. It never invents a hash: a missing platform
is a hard error. Re-running it for the already-pinned version is a no-op
(aside from gofmt alignment of the regenerated fixture).

Usage:
    python3 scripts/update-packaging.py X.Y.Z

X.Y.Z is the published release version to pin (e.g. 0.6.0).
"""

from __future__ import annotations

import hashlib
import json
import re
import sys
import urllib.request
from pathlib import Path

REPO = "20Youssef10/golab"
ROOT = Path(__file__).resolve().parent.parent
PACKAGING = ROOT / "packaging"
FIXTURE = ROOT / "internal" / "update" / "install_scripts_test.go"


def fetch_checksums(version: str) -> tuple[dict[str, str], str]:
    """Return (asset -> sha256, SHA-256 of the checksums.txt file itself)."""
    url = f"https://github.com/{REPO}/releases/download/v{version}/checksums.txt"
    with urllib.request.urlopen(url, timeout=60) as response:
        raw = response.read()
    out: dict[str, str] = {}
    for line in raw.decode("utf-8").splitlines():
        parts = line.split()
        if len(parts) == 2:
            out[parts[1].lstrip("*")] = parts[0]
    return out, hashlib.sha256(raw).hexdigest()


def require(checksums: dict[str, str], name: str) -> str:
    if name not in checksums:
        raise SystemExit(f"missing {name} in checksums.txt")
    return checksums[name]


def update_brew(version: str, checksums: dict[str, str]) -> None:
    path = PACKAGING / "golab.rb"
    text = path.read_text(encoding="utf-8")
    text = re.sub(r"version '\d+\.\d+\.\d+'", f"version '{version}'", text)
    text = re.sub(
        r"releases/download/v\d+\.\d+\.\d+/", f"releases/download/v{version}/", text
    )
    text = re.sub(r"golab_\d+\.\d+\.\d+_", f"golab_{version}_", text)
    for platform, asset in {
        "darwin_amd64": "darwin_amd64",
        "darwin_arm64": "darwin_arm64",
        "linux_amd64": "linux_amd64",
        "linux_arm64": "linux_arm64",
    }.items():
        digest = require(checksums, f"golab_{version}_{asset}.tar.gz")
        # Replace the sha256 line that follows the matching url.
        pattern = re.compile(
            r"(url 'https://github\.com/[^']+"
            + re.escape(asset)
            + r"\.tar\.gz'\n\s*sha256 ')[0-9a-f]{64}(')"
        )
        text, n = pattern.subn(r"\g<1>" + digest + r"\g<2>", text)
        if n != 1:
            raise SystemExit(f"could not pin brew sha256 for {asset}")
    path.write_text(text, encoding="utf-8")


def update_scoop(version: str, checksums: dict[str, str]) -> None:
    path = PACKAGING / "golab.json"
    data = json.loads(path.read_text(encoding="utf-8"))
    data["version"] = version
    mapping = {
        "64bit": "windows_amd64.tar.gz",
        "arm64": "windows_arm64.tar.gz",
        "32bit": "windows_386.tar.gz",
    }
    for arch, suffix in mapping.items():
        asset = f"golab_{version}_{suffix}"
        data["architecture"][arch]["url"] = (
            f"https://github.com/{REPO}/releases/download/v{version}/{asset}"
        )
        data["architecture"][arch]["hash"] = require(checksums, asset)
    path.write_text(
        json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8"
    )


def update_winget(version: str, checksums: dict[str, str]) -> None:
    installer = PACKAGING / "20Youssef10.golab.installer.yaml"
    text = installer.read_text(encoding="utf-8")
    text = re.sub(r"PackageVersion: \d+\.\d+\.\d+", f"PackageVersion: {version}", text)
    text = re.sub(
        r"ReleaseDate: \"[^\"]+\"",
        'ReleaseDate: "' + __import__("datetime").date.today().isoformat() + '"',
        text,
    )
    for arch, asset in {
        "x64": "windows_amd64.zip",
        "arm64": "windows_arm64.zip",
        "x86": "windows_386.zip",
    }.items():
        digest = require(checksums, f"golab_{version}_{asset}")
        url = f"https://github.com/{REPO}/releases/download/v{version}/golab_{version}_{asset}"
        # Replace the WHOLE per-architecture block, not just the hash: a bump
        # must rewrite the URL as well, otherwise winget downloads the old
        # release assets while claiming the new digests.
        block = re.compile(
            r"InstallerUrl: [^\n]*"
            + re.escape(asset)
            + r"\n(\s*InstallerSha256: )[0-9a-f]{64}"
        )
        text, n = block.subn(
            lambda m: f"InstallerUrl: {url}\n" + m.group(1) + digest, text
        )
        if n != 1:
            raise SystemExit(f"could not pin winget url/hash for {asset}")
    installer.write_text(text, encoding="utf-8")
    for name in ["20Youssef10.golab.yaml", "20Youssef10.golab.locale.en-US.yaml"]:
        path = PACKAGING / name
        text = path.read_text(encoding="utf-8")
        text = re.sub(
            r"PackageVersion: \d+\.\d+\.\d+", f"PackageVersion: {version}", text
        )
        path.write_text(text, encoding="utf-8")


def update_nfpm(version: str) -> None:
    path = PACKAGING / "nfpm.yaml"
    text = path.read_text(encoding="utf-8")
    text = re.sub(r"^version: \d+\.\d+\.\d+$", f"version: {version}", text, flags=re.M)
    path.write_text(text, encoding="utf-8")


def current_packaging_version() -> str:
    text = (PACKAGING / "nfpm.yaml").read_text(encoding="utf-8")
    match = re.search(r"^version: (\d+\.\d+\.\d+)$", text, flags=re.M)
    if not match:
        raise SystemExit("could not read current version from packaging/nfpm.yaml")
    return match.group(1)


def bump_packaging_comments(old: str, new: str) -> None:
    """Rewrite leftover previous-version mentions (comments) in packaging/.

    The per-manifest updaters rewrite every structural field (versions,
    URLs, hashes); what remains are prose mentions such as "pinned to
    v1.0.2", "published v1.0.2 checksums.txt" or "pinned to 1.0.2".
    Boundaries exclude alphanumerics and dots on both sides so a hex
    digest can never be corrupted by a coincidental substring match.
    """
    if old == new:
        return
    patterns = [
        (re.compile(rf"(?<![0-9A-Za-z.])v{re.escape(old)}(?![0-9A-Za-z.])"), f"v{new}"),
        (re.compile(rf"(?<![0-9A-Za-z.]){re.escape(old)}(?![0-9A-Za-z.])"), new),
    ]
    for path in sorted(p for p in PACKAGING.iterdir() if p.is_file()):
        text = path.read_text(encoding="utf-8")
        updated = text
        for pattern, replacement in patterns:
            updated = pattern.sub(replacement, updated)
        if updated != text:
            path.write_text(updated, encoding="utf-8")


def update_install_scripts_fixture(
    version: str, checksums: dict[str, str], checksums_sha256: str
) -> None:
    """Regenerate the publishedV<version> guard fixture from checksums.

    The fixture in internal/update/install_scripts_test.go is an
    independent transcription of the signed checksums.txt; regenerating
    it here (instead of by hand) keeps the CI packaging job and a manual
    run byte-identical. Entries follow checksums.txt line order; run
    gofmt afterwards to align the map values.
    """
    src = FIXTURE.read_text(encoding="utf-8")
    entries = [
        (name, digest)
        for name, digest in checksums.items()
        if name.startswith("golab_")
    ]
    if not entries:
        raise SystemExit("no golab_* assets in checksums.txt")
    tarballs = sum(1 for name, _ in entries if name.endswith(".tar.gz"))
    zips = sum(1 for name, _ in entries if name.endswith(".zip"))
    var_name = "publishedV" + version.replace(".", "")
    lines = [
        f"// {var_name} is an independent transcription of the SIGNED v{version}",
        f"// checksums.txt (all {len(entries)} lines: {tarballs} tar.gz + {zips} windows zip), downloaded from",
        f"// https://github.com/{REPO}/releases/download/v{version}/checksums.txt",
        f"// (SHA-256 of that file: {checksums_sha256}).",
        f"var {var_name} = map[string]string{{",
    ]
    lines.extend(f'\t"{name}": "{digest}",' for name, digest in entries)
    lines.append("}")
    block = "\n".join(lines)
    src, n = re.subn(
        r"// publishedV\d+ is an independent transcription.*?^}",
        lambda _m: block,
        src,
        count=1,
        flags=re.S | re.M,
    )
    if n != 1:
        raise SystemExit("could not locate publishedV fixture block to replace")
    match = re.search(r'const nextVersion = "(\d+\.\d+\.\d+)"', src)
    if not match:
        raise SystemExit("could not locate nextVersion const in fixture")
    old_var = "publishedV" + match.group(1).replace(".", "")
    src = src.replace(old_var, var_name)
    src, n = re.subn(
        r'const nextVersion = "\d+\.\d+\.\d+"',
        f'const nextVersion = "{version}"',
        src,
        count=1,
    )
    if n != 1:
        raise SystemExit("could not bump nextVersion const in fixture")
    FIXTURE.write_text(src, encoding="utf-8")


def main() -> int:
    if len(sys.argv) != 2 or not re.fullmatch(r"\d+\.\d+\.\d+", sys.argv[1]):
        print("usage: update-packaging.py X.Y.Z", file=sys.stderr)
        return 2
    version = sys.argv[1]
    old_version = current_packaging_version()
    checksums, checksums_sha256 = fetch_checksums(version)
    update_brew(version, checksums)
    update_scoop(version, checksums)
    update_winget(version, checksums)
    update_nfpm(version)
    bump_packaging_comments(old_version, version)
    update_install_scripts_fixture(version, checksums, checksums_sha256)
    print(f"packaging pinned to v{version}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
