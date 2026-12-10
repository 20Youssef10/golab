# Homebrew formula for golab - unofficial Go port of the Google Colab CLI.
#
# HONESTY: this formula does NOT build from source and does NOT invent assets.
# It installs the same signed GitHub Release .tar.gz that install.sh verifies
# with sha256sum + cosign. The sha256 values below are copied verbatim from the
# published v0.6.0 checksums.txt (verified reachable at the URLs below).
# Homebrew's own SHA-256 check is the only gate here; the cosign keyless
# signature is checked by install.sh / `golab update --install`, not by brew.
#
# BUMP CHECKLIST (new annotated v<version> tag first):
#   1. copy the darwin_{amd64,arm64} and linux_{amd64,arm64} lines from that
#      release's checksums.txt into the four sha256 fields below;
#   2. replace every occurrence of the previous version in this file
#      (version + 4 URLs, currently pinned to 0.6.0);
#   3. keep internal/version.Number, packaging/golab.json, the winget files
#      and packaging/nfpm.yaml on the same version.
# Validate locally: ruby -c packaging/golab.rb ; brew audit --strict golab.rb
class Golab < Formula
  desc 'Unofficial Go port of the Google Colab CLI'
  homepage 'https://github.com/20Youssef10/golab'
  version '1.0.0'
  license 'Apache-2.0'

  on_macos do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.0/golab_1.0.0_darwin_amd64.tar.gz'
      sha256 'ecb2b609d47ce9531c94bb23251e0e7ac6272b60eebcfcd456a0367e7403b65f'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.0/golab_1.0.0_darwin_arm64.tar.gz'
      sha256 'a0437508ded1846feb5e8d9342ae639dcaa02f1dc7209a92efe40d5618ffa985'
    end
  end

  on_linux do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.0/golab_1.0.0_linux_amd64.tar.gz'
      sha256 'f1b8ac18aa9949deb983a4326cac0a58bbd1b95072e7fb064d340dfb0e684781'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.0/golab_1.0.0_linux_arm64.tar.gz'
      sha256 'fa46b888a7d95eda3f98b7242d0aefa4117d2a16623b320e8fc8bc2edb16dec6'
    end
  end

  def install
    bin.install 'golab'
  end

  test do
    assert_match 'golab', shell_output("#{bin}/golab version")
  end
end
