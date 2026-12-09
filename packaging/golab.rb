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
  version '0.6.0'
  license 'Apache-2.0'

  on_macos do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.6.0/golab_0.6.0_darwin_amd64.tar.gz'
      sha256 'cb4cfe3d4783fc5219d6b755372dbb00419311a6f5460cbe35d5237b2af132c2'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.6.0/golab_0.6.0_darwin_arm64.tar.gz'
      sha256 '18a8607a5f024d14493b03e63f68f39f8be0ef756dc27374fd956e6343fc52c8'
    end
  end

  on_linux do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.6.0/golab_0.6.0_linux_amd64.tar.gz'
      sha256 '024ecfc401cf9c06fe0b7425a576641e2f453e490dac4f80b9f884396df0ca7b'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.6.0/golab_0.6.0_linux_arm64.tar.gz'
      sha256 '15957a23ddf9dd91fbf731d20e17dcc308548d4cdd9a1b5ff832e24a9e959fec'
    end
  end

  def install
    bin.install 'golab'
  end

  test do
    assert_match 'golab', shell_output("#{bin}/golab version")
  end
end
