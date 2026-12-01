# Homebrew formula for golab - unofficial Go port of the Google Colab CLI.
#
# HONESTY: this formula does NOT build from source and does NOT invent assets.
# It installs the same signed GitHub Release .tar.gz that install.sh verifies
# with sha256sum + cosign. The sha256 values below are copied verbatim from the
# published v0.5.0 checksums.txt (verified reachable at the URLs below).
# Homebrew's own SHA-256 check is the only gate here; the cosign keyless
# signature is checked by install.sh / `golab update --install`, not by brew.
#
# BUMP CHECKLIST (new annotated v<version> tag first):
#   1. copy the darwin_{amd64,arm64} and linux_{amd64,arm64} lines from that
#      release's checksums.txt into the four sha256 fields below;
#   2. replace every "0.5.0" in this file (version + 4 URLs);
#   3. keep internal/version.Number, packaging/golab.json, the winget files
#      and packaging/nfpm.yaml on the same version.
# Validate locally: ruby -c packaging/golab.rb ; brew audit --strict golab.rb
class Golab < Formula
  desc 'Unofficial Go port of the Google Colab CLI'
  homepage 'https://github.com/20Youssef10/golab'
  version '0.5.0'
  license 'Apache-2.0'

  on_macos do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.5.0/golab_0.5.0_darwin_amd64.tar.gz'
      sha256 'c6d11fbb781c4338f8881af3e1e3d4794b7cff44e939ea32304444d0cabc5b98'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.5.0/golab_0.5.0_darwin_arm64.tar.gz'
      sha256 'd3ac07c7f8428fc5201377a592a56c2f2cf2701ee5ea602b46ec09e72601d878'
    end
  end

  on_linux do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.5.0/golab_0.5.0_linux_amd64.tar.gz'
      sha256 'ba5bf2dee8d0a93de7041d8f8b011457001eb5c0ac97b60a025d0045b1074b9f'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v0.5.0/golab_0.5.0_linux_arm64.tar.gz'
      sha256 '0fb7a21fbac9075e1b101f2cf13ced6ffacbf4dec67706dd93e44dc674895425'
    end
  end

  def install
    bin.install 'golab'
  end

  test do
    assert_match 'golab', shell_output("#{bin}/golab version")
  end
end
