# Homebrew formula for golab - unofficial Go port of the Google Colab CLI.
#
# HONESTY: this formula does NOT build from source and does NOT invent assets.
# It installs the same signed GitHub Release .tar.gz that install.sh verifies
# with sha256sum + cosign. The sha256 values below are copied verbatim from the
# published v1.0.1 checksums.txt (verified reachable at the URLs below).
# Homebrew's own SHA-256 check is the only gate here; the cosign keyless
# signature is checked by install.sh / `golab update --install`, not by brew.
#
# BUMP CHECKLIST (new annotated v<version> tag first):
#   1. copy the darwin_{amd64,arm64} and linux_{amd64,arm64} lines from that
#      release's checksums.txt into the four sha256 fields below;
#   2. replace every occurrence of the previous version in this file
#      (version + 4 URLs, currently pinned to 1.0.1);
#   3. keep internal/version.Number, packaging/golab.json, the winget files
#      and packaging/nfpm.yaml on the same version.
# Validate locally: ruby -c packaging/golab.rb ; brew audit --strict golab.rb
class Golab < Formula
  desc 'Unofficial Go port of the Google Colab CLI'
  homepage 'https://github.com/20Youssef10/golab'
  version '1.0.1'
  license 'Apache-2.0'

  on_macos do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.1/golab_1.0.1_darwin_amd64.tar.gz'
      sha256 'c097517e4b1d21a1c1d62f7408f51b0c5ae58b2e20d1cb2cac2b07bbf98cef32'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.1/golab_1.0.1_darwin_arm64.tar.gz'
      sha256 'f5444072c34472aaa73b321ac8dd910112e3a4966c55fd1641a2ba39cd3f1f04'
    end
  end

  on_linux do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.1/golab_1.0.1_linux_amd64.tar.gz'
      sha256 '2db54813b091c4e27f79dfe445af06d36f95ed9736f9a26fcef5de7f092f34af'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.1/golab_1.0.1_linux_arm64.tar.gz'
      sha256 '9f9a31b140f071ab0f3b71723b24bfb1fde13c9dcb100836defbdf472dc21703'
    end
  end

  def install
    bin.install 'golab'
  end

  test do
    assert_match 'golab', shell_output("#{bin}/golab version")
  end
end
