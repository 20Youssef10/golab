#!/usr/bin/env python3
"""Pin Homebrew, Scoop, winget and nfpm to a published golab release.

Run AFTER the annotated tag's release workflow has finished and published
checksums.txt. The script fetches that immutable checksums file, extracts the
platform digests and rewrites the four packaging manifests. It never invents a
hash: a missing platform is a hard error.

Usage:
    python3 scripts/update-packaging.py 0.5.0
"""

from __future__ import annotations

import json
import re
import sys
import urllib.request
from pathlib import Path

REPO = "20Youssef10/golab"
ROOT = Path(__file__).resolve().parent.parent
PACKAGING = ROOT / "packaging"


def fetch_checksums(version: str) -> dict[str, str]:
    url = f"https://github.com/{REPO}/releases/download/v{version}/checksums.txt"
    with urllib.request.urlopen(url, timeout=60) as response:
        text = response.read().decode("utf-8")
    out: dict[str, str] = {}
    for line in text.splitlines():
        parts = line.split()
        if len(parts) == 2:
            out[parts[1].lstrip("*")] = parts[0]
    return out


def require(checksums: dict[str, str], name: str) -> str:
    if name not in checksums:
        raise SystemExit(f"missing {name} in checksums.txt")
    return checksums[name]


def update_brew(version: str, checksums: dict[str, str]) -> None:
    path = PACKAGING / "golab.rb"
    text = path.read_text(encoding="utf-8")
    text = re.sub(r"version '\d+\.\d+\.\d+'", f"version '{version}'", text)
    text = re.sub(r"releases/download/v\d+\.\d+\.\d+/", f"releases/download/v{version}/", text)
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
            r"(url 'https://github\.com/[^']+" + re.escape(asset) + r"\.tar\.gz'\n\s*sha256 ')[0-9a-f]{64}(')"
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
        data["architecture"][arch]["url"] = f"https://github.com/{REPO}/releases/download/v{version}/{asset}"
        data["architecture"][arch]["hash"] = require(checksums, asset)
    path.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


def update_winget(version: str, checksums: dict[str, str]) -> None:
    installer = PACKAGING / "20Youssef10.golab.installer.yaml"
    text = installer.read_text(encoding="utf-8")
    text = re.sub(r"PackageVersion: \d+\.\d+\.\d+", f"PackageVersion: {version}", text)
    text = re.sub(r"ReleaseDate: \"[^\"]+\"", 'ReleaseDate: "' + __import__("datetime").date.today().isoformat() + '"', text)
    for arch, asset in {
        "x64": "windows_amd64.zip",
        "arm64": "windows_arm64.zip",
        "x86": "windows_386.zip",
    }.items():
        digest = require(checksums, f"golab_{version}_{asset}")
        url = f"https://github.com/{REPO}/releases/download/v{version}/golab_{version}_{asset}"
        pattern = re.compile(
            r"(InstallerUrl: )[^\n]+(\n\s*InstallerSha256: )[0-9a-f]{64}"
        )
        # Replace per-architecture block by matching the URL suffix.
        block = re.compile(
            r"(InstallerUrl: https://[^\n]*" + re.escape(asset) + r"\n\s*InstallerSha256: )[0-9a-f]{64}"
        )
        text, n = block.subn(r"\g<1>" + digest, text)
        if n != 1:
            # First run after a version bump: URLs still carry the old version.
            old = re.compile(
                r"(InstallerUrl: https://[^\n]*" + re.escape(asset.replace(version, "")) + r"[^\n]*\n\s*InstallerSha256: )[0-9a-f]{64}"
            )
            text, n = old.subn(r"\g<1>" + digest, text)
        if n != 1:
            raise SystemExit(f"could not pin winget sha256 for {asset}")
    installer.write_text(text, encoding="utf-8")
    for name in ["20Youssef10.golab.yaml", "20Youssef10.golab.locale.en-US.yaml"]:
        path = PACKAGING / name
        text = path.read_text(encoding="utf-8")
        text = re.sub(r"PackageVersion: \d+\.\d+\.\d+", f"PackageVersion: {version}", text)
        path.write_text(text, encoding="utf-8")


def update_nfpm(version: str) -> None:
    path = PACKAGING / "nfpm.yaml"
    text = path.read_text(encoding="utf-8")
    text = re.sub(r"^version: \d+\.\d+\.\d+$", f"version: {version}", text, flags=re.M)
    path.write_text(text, encoding="utf-8")


def main() -> int:
    if len(sys.argv) != 2 or not re.fullmatch(r"\d+\.\d+\.\d+", sys.argv[1]):
        print("usage: update-packaging.py X.Y.Z", file=sys.stderr)
        return 2
    version = sys.argv[1]
    checksums = fetch_checksums(version)
    update_brew(version, checksums)
    update_scoop(version, checksums)
    update_winget(version, checksums)
    update_nfpm(version)
    print(f"packaging pinned to v{version}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
