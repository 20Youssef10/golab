# Homebrew formula for golab - unofficial Go port of the Google Colab CLI.
#
# HONESTY: this formula does NOT build from source and does NOT invent assets.
# It installs the same signed GitHub Release .tar.gz that install.sh verifies
# with sha256sum + cosign. The sha256 values below are copied verbatim from the
# published v1.0.3 checksums.txt (verified reachable at the URLs below).
# Homebrew's own SHA-256 check is the only gate here; the cosign keyless
# signature is checked by install.sh / `golab update --install`, not by brew.
#
# BUMP CHECKLIST (new annotated v<version> tag first):
#   1. copy the darwin_{amd64,arm64} and linux_{amd64,arm64} lines from that
#      release's checksums.txt into the four sha256 fields below;
#   2. replace every occurrence of the previous version in this file
#      (version + 4 URLs, currently pinned to 1.0.3);
#   3. keep internal/version.Number, packaging/golab.json, the winget files
#      and packaging/nfpm.yaml on the same version.
# Validate locally: ruby -c packaging/golab.rb ; brew audit --strict golab.rb
class Golab < Formula
  desc 'Unofficial Go port of the Google Colab CLI'
  homepage 'https://github.com/20Youssef10/golab'
  version '1.0.3'
  license 'Apache-2.0'

  on_macos do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.3/golab_1.0.3_darwin_amd64.tar.gz'
      sha256 '3ccd738450400bb905e6acfd041f64ef8d85b5757863ee4a1364194269a19bf9'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.3/golab_1.0.3_darwin_arm64.tar.gz'
      sha256 '56c730c67cacb057d27175e1861c59392c50fa69c4efff6275530b290077418b'
    end
  end

  on_linux do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.3/golab_1.0.3_linux_amd64.tar.gz'
      sha256 '4099197fc14099561faa855e6b5db52d97bf773cefb9bb096a41ab3006f12f09'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.3/golab_1.0.3_linux_arm64.tar.gz'
      sha256 '537723fd178d3a1a91093678d040c5436b70ccbde5304482ad15b403f1acad45'
    end
  end

  def install
    bin.install 'golab'
  end

  test do
    assert_match 'golab', shell_output("#{bin}/golab version")
  end
end
