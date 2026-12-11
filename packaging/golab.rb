# Homebrew formula for golab - unofficial Go port of the Google Colab CLI.
#
# HONESTY: this formula does NOT build from source and does NOT invent assets.
# It installs the same signed GitHub Release .tar.gz that install.sh verifies
# with sha256sum + cosign. The sha256 values below are copied verbatim from the
# published v1.0.2 checksums.txt (verified reachable at the URLs below).
# Homebrew's own SHA-256 check is the only gate here; the cosign keyless
# signature is checked by install.sh / `golab update --install`, not by brew.
#
# BUMP CHECKLIST (new annotated v<version> tag first):
#   1. copy the darwin_{amd64,arm64} and linux_{amd64,arm64} lines from that
#      release's checksums.txt into the four sha256 fields below;
#   2. replace every occurrence of the previous version in this file
#      (version + 4 URLs, currently pinned to 1.0.2);
#   3. keep internal/version.Number, packaging/golab.json, the winget files
#      and packaging/nfpm.yaml on the same version.
# Validate locally: ruby -c packaging/golab.rb ; brew audit --strict golab.rb
class Golab < Formula
  desc 'Unofficial Go port of the Google Colab CLI'
  homepage 'https://github.com/20Youssef10/golab'
  version '1.0.2'
  license 'Apache-2.0'

  on_macos do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.2/golab_1.0.2_darwin_amd64.tar.gz'
      sha256 'e45f8a3d9de9d03e53fea3fc1b234952da1d683f28e78f72277e9ee9362c0894'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.2/golab_1.0.2_darwin_arm64.tar.gz'
      sha256 '4a3a9f3b2012e536d07319638b6012499411bd790054cb1de1c343ec0457948b'
    end
  end

  on_linux do
    on_intel do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.2/golab_1.0.2_linux_amd64.tar.gz'
      sha256 'bb62b5c139d46010cb8a5750e98d3fa45f01270bf79d8b463d22d1db162fedd4'
    end
    on_arm do
      url 'https://github.com/20Youssef10/golab/releases/download/v1.0.2/golab_1.0.2_linux_arm64.tar.gz'
      sha256 '162ad661973982b1da386ab971d9ccc82bfbfa980f664e20261e3f3697653265'
    end
  end

  def install
    bin.install 'golab'
  end

  test do
    assert_match 'golab', shell_output("#{bin}/golab version")
  end
end
