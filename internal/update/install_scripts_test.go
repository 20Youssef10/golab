package update

// The installers must never fetch-and-run unverified code. Static assertions
// pin the policy; the local --verify-only mode of install.sh is exercised with
// a fake cosign so the checksum/signature gate is tested, not just documented.
// The same file guards the packaging configs and the release/docker pipelines
// that produce the bytes those installers consume.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// nextVersion is the published, signed release that every third-party channel
// manifest pins. It carries the 13 CLI .tar.gz archives and the 3 winget .zip
// repacks, all signed at the same tag. (v1.0.0 ships one binary: MCP is the
// `golab mcp` subcommand, so there is no golab-mcp entry to pin.)
const nextVersion = "1.0.0"

// cosignBootstrapVersion is the pinned verifier release. Both installers must
// bootstrap exactly this version when the local cosign is missing or too old:
// v0.3 sigstore bundles use --new-bundle-format, which older clients misreport
// as a bad signature.
const cosignBootstrapVersion = "2.6.5"

// cosignPublishedV265 is an independent transcription of the SIGNED static
// binaries in https://github.com/sigstore/cosign/releases/download/v2.6.5/cosign_checksums.txt
// (SHA-256 of that file:
// 4037b3c8d222e970cf0c030147471f44743626323cb0904820e59869e03968ef).
// The linux-amd64 value was additionally verified by downloading the published
// binary and hashing the bytes. Never fabricate these: a wrong pin would make
// bootstrap install an unverified verifier.
var cosignPublishedV265 = map[string]string{
	"cosign-linux-amd64":       "c3b4f5410e608af03a5eb0aaac84a4313d8da131248e08ff1759ac70c79d1644",
	"cosign-linux-arm64":       "426193b4c5da4d4d643e822f48fe0cc8a476ca1782a272704831f5a0cef716d7",
	"cosign-linux-arm":         "5eeda8f80117783b03dcbaa7f74d0aeb52bd42218fa509274a0bf4c030802331",
	"cosign-darwin-amd64":      "0f8a1a70c81de9740a2b62e91307ff396ce54e7dd80568d42411bb2d9d44269c",
	"cosign-darwin-arm64":      "4d41cc18f0563907c0c785b51db76e1d1af10db4422b605ba876b1758e1771ab",
	"cosign-windows-amd64.exe": "19ec346d0050f59ffad9694da97ef9704be34ec60ddc41c5f1d16d8619385825",
}

const cosignChecksumsDigest = "4037b3c8d222e970cf0c030147471f44743626323cb0904820e59869e03968ef"

// publishedV100 is an independent transcription of the SIGNED v1.0.0
// checksums.txt (all 16 lines: 13 tar.gz + 3 windows zip), downloaded from
// https://github.com/20Youssef10/golab/releases/download/v1.0.0/checksums.txt
// (SHA-256 of that file: 841932cae2b2cc045dffed0503dc66efaf243d844e5b1bdd1d8d90f7d6ed4a78).
var publishedV100 = map[string]string{
	"golab_1.0.0_darwin_amd64.tar.gz":  "ecb2b609d47ce9531c94bb23251e0e7ac6272b60eebcfcd456a0367e7403b65f",
	"golab_1.0.0_darwin_arm64.tar.gz":  "a0437508ded1846feb5e8d9342ae639dcaa02f1dc7209a92efe40d5618ffa985",
	"golab_1.0.0_freebsd_386.tar.gz":   "7f8247a2a443bb5d58f272b0dda2e6f42c06fc3129865e865448c3fb46d7d078",
	"golab_1.0.0_freebsd_amd64.tar.gz": "e9f1f77c315f1820e2fb44048b55bcd6b798227ace9f02737d49c6889f4920e9",
	"golab_1.0.0_freebsd_arm64.tar.gz": "11cb413522ea98813e6ddb7c36d390fd4c209f92f0334a85df9f9962142c4cb5",
	"golab_1.0.0_linux_386.tar.gz":     "1c6a090c882de7adbb3a4422ca823ea9342257795d3625cf99a90483299d4ccc",
	"golab_1.0.0_linux_amd64.tar.gz":   "f1b8ac18aa9949deb983a4326cac0a58bbd1b95072e7fb064d340dfb0e684781",
	"golab_1.0.0_linux_arm.tar.gz":     "1ed4b73a693412ff3093a4ba416b3b59c2e24d1a8499a6742f2671280c4873c9",
	"golab_1.0.0_linux_arm64.tar.gz":   "fa46b888a7d95eda3f98b7242d0aefa4117d2a16623b320e8fc8bc2edb16dec6",
	"golab_1.0.0_linux_riscv64.tar.gz": "cedd2fba877dc24ace88b8bbf478234439e3d29e4d0906d41d82c24b618f2dc8",
	"golab_1.0.0_windows_386.tar.gz":   "e4ac1f3427afda7c3f81659077e4d39db4b9e2c050960e6b348d4b9898167b93",
	"golab_1.0.0_windows_386.zip":      "a0ad2b95f2ce7774ddb37049d601c54111c908d4eb8c74d101f6709f42553ed9",
	"golab_1.0.0_windows_amd64.tar.gz": "7c170fefd1432d1f3353590145bfd676256ca4c7c86d2d5e9ef17322ea3680ae",
	"golab_1.0.0_windows_amd64.zip":    "70174868305960224bd36a3ed6515a3e8bc56626228d24ba2695e53fa8eeb143",
	"golab_1.0.0_windows_arm64.tar.gz": "298e33fa2efc8fc1405287dc914a74fa259534893936966517c8a7adb12ec143",
	"golab_1.0.0_windows_arm64.zip":    "13329ada27fc9355e6fc840edd07a2ab4d83a7a416009a3d1c11c8be83aa8622",
}

// staleV040Hashes are the v0.4.0 digests that used to live in brew/scoop.
// None may survive the v0.5.0 bump.
var staleV040Hashes = []string{
	"fa251d3c6272911faaa0311fecb5cb1bb5ef8f8914fb21dfa49f737f7152fcaa",
	"947404c361c878438e0ba808b7c02130231545e3b869ce333dbac190d229318f",
	"ff1d218ee0dce37a9ee88a32632322b7f16eeaa024ca135082c4b7c17bc3fda5",
	"aea6cfbde8e6d48c8f3aee9c9790ff210ea8ba8c117390a1debd536a634a044f",
	"0dcd2beab1f822fe72bd46118aa1c51098ed956d2c38c75fe3c9af21ba692b92",
	"be75d3dd552d2d614da63be650daee8b1b7896158c766924fadf390c2a1616c6",
	"25ecd7a02fa0d0c65db438cd4271152d92fb7e0f55063f7211d5cbcf936f6d07",
}

// cosignStub writes a fake cosign that reports plainOut for `cosign version`
// (jsonOut for `cosign version --output json` when non-empty) and exits
// signExit for `cosign verify-blob`. It makes the version gate and the
// signature gate independently testable without a real cosign binary.
func cosignStub(t *testing.T, binDir, plainOut, jsonOut string, signExit int) {
	t.Helper()
	body := fmt.Sprintf(`#!/usr/bin/env bash
if [[ ${1:-} == "version" ]]; then
  if [[ ${2:-} == "--output" ]]; then printf '%%s\n' %q; else printf '%%s\n' %q; fi
  exit 0
fi
exit %d
`, jsonOut, plainOut, signExit)
	if err := os.WriteFile(filepath.Join(binDir, "cosign"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// sourceInstallScript runs a bash snippet with install.sh sourced, so the
// capability resolver functions can be exercised directly. pathEnv is the
// script's entire PATH (a minimal dir for fallback tests, or a dir prepended
// to the host PATH); the installer's main is guarded by BASH_SOURCE so sourcing
// it never starts an install.
func sourceInstallScript(t *testing.T, pathEnv, snippet string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", snippet)
	cmd.Env = append(os.Environ(),
		"PATH="+pathEnv,
		"GOLAB_INSTALL_SCRIPT="+script,
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// minimalBinDir builds a PATH with only the named tools. Hiding curl, tar,
// sha256sum, mktemp and cosign exercises the fallback chains rather than the
// host's preferred implementations.
func minimalBinDir(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	// Fake tools use #!/usr/bin/env bash, so every stripped PATH needs these.
	for _, tool := range append([]string{"bash", "env"}, tools...) {
		src, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("tool %q unavailable for stripped-PATH test", tool)
		}
		if err := os.Symlink(src, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInstallScriptVerificationGate(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	root := filepath.Join("..", "..")
	script := filepath.Join(root, "install.sh")
	syntax := exec.Command(bash, "-n", script)
	if out, err := syntax.CombinedOutput(); err != nil {
		t.Fatalf("install.sh syntax: %v (%s)", err, out)
	}
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, needle := range []string{
		`"$COSIGN_BIN" verify-blob`, "--certificate-identity-regexp", "--certificate-oidc-issuer",
		"sha256_file", "checksums.txt", "20Youssef10/golab", "--verify-only",
		// The single golab binary (MCP is `golab mcp`) and the flat skills
		// bundle ship in the signed archive.
		"golab mcp", "--no-skills", "--skills-dir", "XDG_DATA_HOME",
		"golab-skills.tar.gz", "golab-operations", "colab-mcp",
		"tar -xzf \"$tmp/$asset\" -C \"$tmp\" golab-skills.tar.gz",
		"install_file", "--help", "-x \"$install_dir/golab\"",
		// cosign >= v2.6.5 is required before verification; older clients
		// cannot read v0.3 --new-bundle-format bundles.
		"MIN_COSIGN_VERSION", "2.6.5", "require_cosign_version",
		"cosign version", "GitVersion:", "too old", "go install github.com/sigstore/cosign/v2/cmd/cosign@latest",
	} {
		if !strings.Contains(s, needle) {
			t.Fatalf("install.sh is missing %q", needle)
		}
	}
	if strings.Contains(s, "curl -fsSL") && strings.Contains(s, "| bash") {
		t.Fatal("install.sh fetches and runs unverified content")
	}
	// Verification must happen before any extraction or installation.
	verifyAt := strings.Index(s, `verify_local "$tmp/$asset" "$tmp/${asset}.sigstore.json" "$tmp/checksums.txt"`)
	extractAt := strings.Index(s, "tar -xzf")
	if verifyAt < 0 || extractAt < 0 || verifyAt > extractAt {
		t.Fatal("install.sh extracts before verifying the archive")
	}
	if runtime.GOOS == "windows" {
		// install.sh is a Unix installer: its own OS switch says "use
		// install.ps1 on Windows". Git Bash's CRLF handling and sha256sum
		// output differ from Unix, so the shell-level checksum/cosign gate
		// is exercised on Unix runners only. The static policy assertions
		// above and TestPowerShellInstallScriptPolicy still run everywhere.
		t.Skip("install.sh --verify-only requires a Unix shell")
	}

	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(dir, "golab_1.2.3_linux_amd64.tar.gz")
	artifactBytes := []byte("fake release archive")
	if err := os.WriteFile(artifact, artifactBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(artifactBytes)
	name := filepath.Base(artifact)
	checksums := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(checksums,
		[]byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), name)), 0o644); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "release.sigstore.json")
	if err := os.WriteFile(bundle, []byte("bundle"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeCosign := func(exitCode int) {
		cosignStub(t, binDir, "GitVersion: v2.6.5", "", exitCode)
	}
	runVerify := func() error {
		cmd := exec.Command(bash, script, "--verify-only", artifact, bundle, checksums)
		cmd.Env = append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	}
	writeCosign(0)
	if err := runVerify(); err != nil {
		t.Fatalf("valid artifact rejected: %v", err)
	}
	writeCosign(1)
	if err := runVerify(); err == nil {
		t.Fatal("invalid cosign signature was accepted")
	}
	writeCosign(0)
	if err := os.WriteFile(artifact, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runVerify(); err == nil {
		t.Fatal("checksum mismatch was accepted")
	}
}

// TestInstallScriptCosignMinimumVersion reproduces the live finding: cosign
// v2.4.1 cannot read v0.3 --new-bundle-format bundles and fails with a
// confusing "signature verification failed". The installer must reject it
// before verification with an upgrade hint, accept v2.6.5, compare numerically
// (2.10.0 > 2.6.5), and read both `GitVersion:` and JSON output forms.
func TestInstallScriptCosignMinimumVersion(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash unavailable")
	}
	if runtime.GOOS == "windows" {
		t.Skip("install.sh --verify-only requires a Unix shell")
	}
	binDir := t.TempDir()
	// Bootstrap is deliberately disabled in this harness: the cases below pin
	// the actionable error shown when NO viable bootstrap exists. The success
	// path of bootstrap is exercised separately in
	// TestInstallScriptCosignBootstrapVerification.
	versionSnippet := `
source "$GOLAB_INSTALL_SCRIPT"
bootstrap_cosign() { return 1; }
os=linux; arch=amd64
require_cosign_version ""
`
	run := func() (string, error) {
		return sourceInstallScript(t, binDir+string(os.PathListSeparator)+os.Getenv("PATH"), versionSnippet)
	}

	cases := []struct {
		name        string
		plain, json string
		wantErr     bool
		wantText    []string
	}{
		{"old plain v2.4.1", "GitVersion: v2.4.1", "", true, []string{"too old", "v2.6.5", "upgrade"}},
		{"new plain v2.6.5", "GitVersion: v2.6.5", "", false, nil},
		{"new json v2.6.5", "", `{"GitVersion": "v2.6.5"}`, false, nil},
		{"old json v2.4.1", "", `{"GitVersion": "v2.4.1"}`, true, []string{"too old", "v2.6.5"}},
		{"numeric not lexical v2.10.0", "GitVersion: v2.10.0", "", false, nil},
		{"unparseable", "no version here", "", true, []string{"could not parse", "v2.6.5"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cosignStub(t, binDir, tc.plain, tc.json, 0)
			out, err := run()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("old/unknown cosign was accepted: %s", out)
				}
				for _, needle := range tc.wantText {
					if !strings.Contains(strings.ToLower(out), strings.ToLower(needle)) {
						t.Errorf("error %q is missing %q", out, needle)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("valid cosign was rejected: %v: %s", err, out)
			}
		})
	}
}

type tarEntry struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	Type    string `json:"type,omitempty"` // file (default), dir, symlink
	Link    string `json:"link,omitempty"`
	Exec    bool   `json:"exec,omitempty"`
}

// writeTarGzRaw builds an archive with exact member names (including hostile
// ones such as ../escape) without going through the host filesystem.
func writeTarGzRaw(t *testing.T, path string, entries []tarEntry) {
	t.Helper()
	dir := t.TempDir()
	py := filepath.Join(dir, "mk.py")
	body := `import io, json, sys, tarfile
archive, datafile = sys.argv[1], sys.argv[2]
with open(datafile, encoding="utf-8") as f:
    entries = json.load(f)
with tarfile.open(archive, "w:gz") as tf:
    for e in entries:
        ti = tarfile.TarInfo(e["name"])
        kind = e.get("type", "file")
        if kind == "symlink":
            ti.type = tarfile.SYMTYPE
            ti.linkname = e.get("link", "")
            tf.addfile(ti)
        elif kind == "dir":
            ti.type = tarfile.DIRTYPE
            ti.mode = 0o755
            tf.addfile(ti)
        else:
            data = e.get("content", "").encode()
            ti.size = len(data)
            ti.mode = 0o755 if e.get("exec") else 0o644
            tf.addfile(ti, io.BytesIO(data))
`
	if err := os.WriteFile(py, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	datafile := filepath.Join(dir, "entries.json")
	if err := os.WriteFile(datafile, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", py, path, datafile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tar fixture: %v (%s)", err, out)
	}
}

func writeFakeTool(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestInstallScriptBootstrapPolicy pins the self-bootstrapping contract:
// every former hard dependency must have a fallback chain, and cosign v2.6.5
// is bootstrapped from the official release with a REAL pinned digest.
func TestInstallScriptBootstrapPolicy(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, needle := range []string{
		// download: curl -> wget -> python3 urllib, HTTPS only
		"http_get", "curl -fsSL", "--proto =https", "--proto-redir =https",
		"wget -q --https-only", "urllib.request",
		"refusing non-HTTPS download", "refusing non-HTTPS redirect",
		"no usable HTTPS downloader",
		// hashing: sha256sum -> shasum -> openssl -> python3 hashlib
		"sha256sum", "shasum -a 256", "openssl dgst -sha256", "hashlib.sha256",
		"no usable SHA-256 implementation",
		// archive: tar -> python3 tarfile with the same allowlist/traversal gate
		"make_temp_dir", "umask 077", "golab-install.$$", "GOLAB_VERIFY_TMP_DIR",
		"list_archive_members", "extract_members", "tarfile.open",
		"unexpected member in archive", "archive member escapes destination",
		"unsafe archive member type", "issym()", "islnk()",
		// cosign bootstrap: pinned release, checksums.txt verified twice
		"COSIGN_VERSION=\"v" + cosignBootstrapVersion + "\"",
		"cosign_checksums.txt", "COSIGN_CHECKSUMS_SHA256", "cosign_pinned_sha256",
		"cosign_checksums.txt digest mismatch", "cosign bootstrap checksum mismatch",
		"cosign_asset_for", "bootstrap_cosign", "no pinned cosign",
		// file install: install -> cp+chmod -> python3 (zero prerequisites)
		"install_file", "no usable file installer",
		// CLI contract unchanged
		"--verify-only", "--no-skills", "--skills-dir", "golab mcp", "--help",
	} {
		if !strings.Contains(s, needle) {
			t.Errorf("install.sh is missing %q", needle)
		}
	}
	for _, forbidden := range []string{
		"need curl", "need tar", "need mktemp", "need sha256sum", "need cosign",
		"required command 'cosign'", "http://github.com",
	} {
		if strings.Contains(s, forbidden) {
			t.Errorf("install.sh still has hard dependency %q", forbidden)
		}
	}
	for asset, digest := range cosignPublishedV265 {
		if !strings.Contains(s, digest) {
			t.Errorf("install.sh is missing the real pinned digest for %s (%s)", asset, digest)
		}
		if !strings.Contains(s, asset) {
			t.Errorf("install.sh is missing the pinned cosign asset %s", asset)
		}
	}
	if !strings.Contains(s, cosignChecksumsDigest) {
		t.Errorf("install.sh is missing the pinned cosign_checksums.txt digest %s", cosignChecksumsDigest)
	}
	if !strings.Contains(s, `COSIGN_BASE="https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}"`) {
		t.Error("install.sh does not pin the cosign release download URL")
	}
	// A local `tmp` in install_main goes out of scope before EXIT: the trap
	// must read a global or `set -u` fails after a successful installation.
	if !strings.Contains(s, `trap 'cleanup_temp "${GOLAB_TMP_DIR:-}"' EXIT`) {
		t.Error("install.sh EXIT trap does not use a scoped-safe temp dir global")
	}
}

// TestInstallScriptFallbackChains exercises the capability resolver with a
// deliberately stripped PATH: no curl, tar, sha256sum, mktemp or cosign.
func TestInstallScriptFallbackChains(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh fallback chains require a Unix shell")
	}

	// Hashing: each preferred tool fails in turn; the next one must produce
	// the correct digest of the same bytes.
	payload := []byte("bootstrap-hash-fixture")
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])
	file := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(file, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	hashSnippet := `source "$GOLAB_INSTALL_SCRIPT"
sha256_file "$PAYLOAD"
`
	fallbacks := []struct {
		name  string
		tools []string
	}{
		{"shasum", []string{"shasum", "awk"}},
		{"openssl", []string{"openssl", "awk"}},
		{"python3", []string{"python3"}},
	}
	for _, tc := range fallbacks {
		t.Run("hash/"+tc.name, func(t *testing.T) {
			dir := minimalBinDir(t, tc.tools...)
			if tc.name == "shasum" {
				writeFakeTool(t, dir, "sha256sum", "exit 1")
			} else {
				writeFakeTool(t, dir, "sha256sum", "exit 1")
				writeFakeTool(t, dir, "shasum", "exit 1")
			}
			cmd := exec.Command("bash", "-c", hashSnippet)
			cmd.Env = append(os.Environ(), "PATH="+dir, "PAYLOAD="+file,
				"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s fallback: %v (%s)", tc.name, err, out)
			}
			if got := strings.TrimSpace(string(out)); got != wantHash {
				t.Fatalf("%s fallback hash = %q, want %q", tc.name, got, wantHash)
			}
		})
	}

	// Download: a failing curl must fall through to wget, then to python3.
	downloadSnippet := `source "$GOLAB_INSTALL_SCRIPT"
http_get "https://example.invalid/release.bin" "$DEST"
cat "$DEST"
`
	t.Run("download/wget", func(t *testing.T) {
		dir := minimalBinDir(t, "cat")
		writeFakeTool(t, dir, "curl", "exit 1")
		writeFakeTool(t, dir, "wget", `
dest=""
while [[ $# -gt 0 ]]; do
  case "$1" in -O) dest="$2"; shift 2 ;; *) shift ;; esac
done
printf 'wget-ok' > "$dest"
`)
		dest := filepath.Join(t.TempDir(), "out.bin")
		cmd := exec.Command("bash", "-c", downloadSnippet)
		cmd.Env = append(os.Environ(), "PATH="+dir, "DEST="+dest,
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wget fallback: %v (%s)", err, out)
		}
		if strings.TrimSpace(string(out)) != "wget-ok" {
			t.Fatalf("wget fallback output = %q", out)
		}
	})
	t.Run("download/python3", func(t *testing.T) {
		dir := minimalBinDir(t, "cat")
		writeFakeTool(t, dir, "curl", "exit 1")
		writeFakeTool(t, dir, "python3", `printf 'python-ok' > "$3"`)
		dest := filepath.Join(t.TempDir(), "out.bin")
		cmd := exec.Command("bash", "-c", downloadSnippet)
		cmd.Env = append(os.Environ(), "PATH="+dir, "DEST="+dest,
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("python3 fallback: %v (%s)", err, out)
		}
		if strings.TrimSpace(string(out)) != "python-ok" {
			t.Fatalf("python3 fallback output = %q", out)
		}
	})
	t.Run("download/https-only", func(t *testing.T) {
		dir := minimalBinDir(t)
		cmd := exec.Command("bash", "-c", `source "$GOLAB_INSTALL_SCRIPT"
http_get "http://example.invalid/plain.bin" "$DEST"
`)
		cmd.Env = append(os.Environ(), "PATH="+dir,
			"DEST="+filepath.Join(t.TempDir(), "out.bin"),
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "refusing non-HTTPS download") {
			t.Fatalf("plaintext download was not rejected: %v (%s)", err, out)
		}
	})
	t.Run("download/no-capability", func(t *testing.T) {
		dir := minimalBinDir(t, "mkdir")
		cmd := exec.Command("bash", "-c", `source "$GOLAB_INSTALL_SCRIPT"
http_get "https://example.invalid/release.bin" "$DEST"
`)
		cmd.Env = append(os.Environ(), "PATH="+dir,
			"DEST="+filepath.Join(t.TempDir(), "out.bin"),
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "no usable HTTPS downloader") {
			t.Fatalf("missing downloader was not actionable: %v (%s)", err, out)
		}
	})

	// Temp dir: with no mktemp the fallback must be private (0700).
	t.Run("tempdir/fallback", func(t *testing.T) {
		dir := minimalBinDir(t, "mkdir")
		cmd := exec.Command("bash", "-c", `source "$GOLAB_INSTALL_SCRIPT"
make_temp_dir
`)
		cmd.Env = append(os.Environ(), "PATH="+dir, "TMPDIR="+t.TempDir(),
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("mktemp fallback: %v (%s)", err, out)
		}
		got := strings.TrimSpace(string(out))
		st, err := os.Stat(got)
		if err != nil {
			t.Fatalf("temp dir %q: %v", got, err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("temp dir mode = %o, want 700", st.Mode().Perm())
		}
	})

	// Extraction with python tarfile only (no tar binary in PATH).
	extractSnippet := `source "$GOLAB_INSTALL_SCRIPT"
extract_members "$ARCHIVE" "$DEST" "$MODE" $ARGS
`
	runExtract := func(t *testing.T, archive, mode string, args []string, dest string) (string, error) {
		t.Helper()
		dir := minimalBinDir(t, "python3")
		cmd := exec.Command("bash", "-c", extractSnippet)
		cmd.Env = append(os.Environ(),
			"PATH="+dir, "ARCHIVE="+archive, "DEST="+dest, "MODE="+mode,
			"ARGS="+strings.Join(args, " "), "GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Run("extract/flat", func(t *testing.T) {
		archive := filepath.Join(t.TempDir(), "outer.tar.gz")
		writeTarGzRaw(t, archive, []tarEntry{
			{Name: "golab", Content: "cli", Exec: true},
			{Name: "golab-mcp", Content: "mcp", Exec: true},
			{Name: "golab-skills.tar.gz", Content: "skills"},
		})
		dest := t.TempDir()
		out, err := runExtract(t, archive, "flat", []string{"golab", "golab-mcp", "golab-skills.tar.gz"}, dest)
		if err != nil {
			t.Fatalf("flat extraction: %v (%s)", err, out)
		}
		for name, want := range map[string]string{"golab": "cli", "golab-mcp": "mcp", "golab-skills.tar.gz": "skills"} {
			got, err := os.ReadFile(filepath.Join(dest, name))
			if err != nil || string(got) != want {
				t.Fatalf("extracted %s = %q, want %q (%v)", name, got, want, err)
			}
		}
	})
	t.Run("extract/unexpected-member", func(t *testing.T) {
		archive := filepath.Join(t.TempDir(), "outer.tar.gz")
		writeTarGzRaw(t, archive, []tarEntry{
			{Name: "golab", Content: "cli", Exec: true},
			{Name: "evil", Content: "unexpected"},
		})
		out, err := runExtract(t, archive, "flat", []string{"golab", "golab-mcp", "golab-skills.tar.gz"}, t.TempDir())
		if err == nil || !strings.Contains(out, "unexpected member in archive") {
			t.Fatalf("unexpected member was accepted: %v (%s)", err, out)
		}
	})
	t.Run("extract/traversal", func(t *testing.T) {
		archive := filepath.Join(t.TempDir(), "skills.tar.gz")
		writeTarGzRaw(t, archive, []tarEntry{
			{Name: "golab-operations/SKILL.md", Content: "ok"},
			{Name: "golab-operations/../../escape.txt", Content: "escaped"},
		})
		out, err := runExtract(t, archive, "skills", []string{"golab-operations", "colab-mcp"}, t.TempDir())
		if err == nil || !strings.Contains(out, "escapes destination") {
			t.Fatalf("traversal member was accepted: %v (%s)", err, out)
		}
	})
	t.Run("extract/symlink", func(t *testing.T) {
		archive := filepath.Join(t.TempDir(), "outer.tar.gz")
		writeTarGzRaw(t, archive, []tarEntry{
			{Name: "golab", Type: "symlink", Link: "/etc/passwd"},
		})
		out, err := runExtract(t, archive, "flat", []string{"golab", "golab-mcp", "golab-skills.tar.gz"}, t.TempDir())
		if err == nil || !strings.Contains(out, "unsafe archive member type") {
			t.Fatalf("symlink member was accepted: %v (%s)", err, out)
		}
	})
	t.Run("extract/skills", func(t *testing.T) {
		archive := filepath.Join(t.TempDir(), "skills.tar.gz")
		writeTarGzRaw(t, archive, []tarEntry{
			{Name: "golab-operations/SKILL.md", Content: "op"},
			{Name: "colab-mcp/SKILL.md", Content: "mcp"},
			{Name: "evil/SKILL.md", Content: "unexpected"},
		})
		out, err := runExtract(t, archive, "skills", []string{"golab-operations", "colab-mcp"}, t.TempDir())
		if err == nil || !strings.Contains(out, "unexpected member in archive") {
			t.Fatalf("out-of-allowlist skill was accepted: %v (%s)", err, out)
		}
	})
}

// TestInstallScriptCosignBootstrapVerification proves the bootstrap downloads
// the pinned release, verifies the checksums file AND the binary against real
// digests, and refuses a tampered payload. Pin overrides are test-local: the
// production pins are checked by TestInstallScriptBootstrapPolicy.
func TestInstallScriptCosignBootstrapVerification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh bootstrap requires a Unix shell")
	}
	dir := t.TempDir()
	fixtures := filepath.Join(dir, "fixtures")
	boot := filepath.Join(dir, "boot")
	for _, d := range []string{fixtures, boot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	payload := `#!/usr/bin/env bash
if [[ ${1:-} == version ]]; then printf '{"GitVersion":"v2.6.5"}\n'; fi
exit 0
`
	payloadPath := filepath.Join(fixtures, "cosign-linux-amd64")
	if err := os.WriteFile(payloadPath, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(payload))
	payloadDigest := hex.EncodeToString(sum[:])
	checksumsPath := filepath.Join(fixtures, "cosign_checksums.txt")
	if err := os.WriteFile(checksumsPath,
		[]byte(fmt.Sprintf("%s  cosign-linux-amd64\n", payloadDigest)), 0o644); err != nil {
		t.Fatal(err)
	}
	snippet := `source "$GOLAB_INSTALL_SCRIPT"
http_get() { cp "$FIXTURES/$(basename "$1")" "$2"; }
COSIGN_CHECKSUMS_SHA256="$(sha256sum "$FIXTURES/cosign_checksums.txt" | awk '{print $1}')"
cosign_pinned_sha256() { [ "$1" = cosign-linux-amd64 ] && printf '%s' "$PAYLOAD_DIGEST"; }
os=linux; arch=amd64
bootstrap_cosign "$BOOT"
"$COSIGN_BIN" version --output json
`
	run := func() (string, error) {
		cmd := exec.Command("bash", "-c", snippet)
		cmd.Env = append(os.Environ(),
			"FIXTURES="+fixtures, "BOOT="+boot, "PAYLOAD_DIGEST="+payloadDigest,
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run()
	if err != nil {
		t.Fatalf("verified cosign bootstrap failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "v2.6.5") {
		t.Fatalf("bootstrapped cosign reported no pinned version: %s", out)
	}
	// Tamper with the binary after the checksum file was published: bootstrap
	// must refuse it even though the URL and release are unchanged.
	if err := os.WriteFile(payloadPath, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(boot)
	if err := os.MkdirAll(boot, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err = run()
	if err == nil || !strings.Contains(out, "cosign bootstrap checksum mismatch") {
		t.Fatalf("tampered cosign was accepted: %v (%s)", err, out)
	}
}

func mustAbsScript(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// TestPackagingConfigsPinSignedRelease guards the package-channel configs:
// brew/scoop/nfpm and winget must all pin the PUBLISHED signed release
// named by nextVersion.
// Every download hash must equal publishedV100's value for its OWN asset name,
// so a right-hash/wrong-platform pairing cannot pass. nfpm packages a locally
// built binary and therefore carries no release hash.
func TestPackagingConfigsPinSignedRelease(t *testing.T) {
	base := "https://github.com/20Youssef10/golab/releases/download/v" + nextVersion

	// Build the valid digest set and the winget zip digests from the fixture,
	// never from the manifests under test.
	valid := make(map[string]bool, len(publishedV100))
	tarOnly := make(map[string]bool)
	publishedZips := make(map[string]string)
	for asset, sum := range publishedV100 {
		valid[sum] = true
		if strings.HasSuffix(asset, ".zip") {
			publishedZips[asset] = sum
		} else {
			tarOnly[sum] = true
		}
	}
	if len(publishedZips) != 3 {
		t.Fatalf("fixture has %d zip assets, want 3", len(publishedZips))
	}

	root := filepath.Join("..", "..", "packaging")
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("packaging/%s: %v", name, err)
		}
		return string(raw)
	}
	files := []string{
		"golab.rb", "golab.json", "nfpm.yaml",
		"20Youssef10.golab.installer.yaml",
		"20Youssef10.golab.locale.en-US.yaml",
		"20Youssef10.golab.yaml",
	}
	for _, name := range files {
		s := read(name)
		if !strings.Contains(s, nextVersion) {
			t.Errorf("packaging/%s is not pinned to version %s", name, nextVersion)
		}
		for _, stale := range staleV040Hashes {
			if strings.Contains(s, stale) {
				t.Errorf("packaging/%s still has stale v0.4.0 hash %s", name, stale)
			}
		}
		if strings.Contains(s, "REPLACE_AT_RELEASE") {
			t.Errorf("packaging/%s still has a release-time hash placeholder", name)
		}
	}

	// Only channels that download a release asset carry a canonical URL:
	// nfpm builds locally, and the winget version/locale manifests are metadata.
	for _, name := range []string{"golab.rb", "golab.json", "20Youssef10.golab.installer.yaml"} {
		if !strings.Contains(read(name), base) {
			t.Errorf("packaging/%s has no canonical pinned release URL %s", name, base)
		}
	}

	hex64 := regexp.MustCompile(`\b[0-9a-fA-F]{64}\b`)

	// Homebrew: four digests, each bound to its own darwin/linux asset.
	brew := read("golab.rb")
	if !strings.Contains(brew, "version '"+nextVersion+"'") {
		t.Error("packaging/golab.rb version field is not pinned to " + nextVersion)
	}
	brewPair := regexp.MustCompile(`url '(https://[^']+/golab_` + regexp.QuoteMeta(nextVersion) + `_([a-z0-9_]+)\.tar\.gz)'\s*\n\s*sha256 '([0-9a-fA-F]{64})'`)
	brewPairs := brewPair.FindAllStringSubmatch(brew, -1)
	if len(brewPairs) != 4 {
		t.Fatalf("brew has %d url/hash pairs, want 4: %v", len(brewPairs), brewPairs)
	}
	for _, pair := range brewPairs {
		asset := "golab_" + nextVersion + "_" + pair[2] + ".tar.gz"
		hash := strings.ToLower(pair[3])
		want, ok := publishedV100[asset]
		if !ok {
			t.Errorf("brew references unpublished asset %s", asset)
			continue
		}
		if hash != want {
			t.Errorf("brew hash for %s = %s, want published %s", asset, hash, want)
		}
	}

	// Scoop: three digests for the Windows tar.gz repacks it installs.
	scoop := read("golab.json")
	if !strings.Contains(scoop, `"version": "`+nextVersion+`"`) {
		t.Error("packaging/golab.json version field is not pinned to " + nextVersion)
	}
	scoopPair := regexp.MustCompile(`"url": "[^"]+/golab_` + regexp.QuoteMeta(nextVersion) + `_(windows_[a-z0-9_]+)\.tar\.gz",\s*"hash": "([0-9a-fA-F]{64})"`)
	scoopPairs := scoopPair.FindAllStringSubmatch(scoop, -1)
	if len(scoopPairs) != 3 {
		t.Fatalf("scoop has %d url/hash pairs, want 3: %v", len(scoopPairs), scoopPairs)
	}
	for _, pair := range scoopPairs {
		asset := "golab_" + nextVersion + "_" + pair[1] + ".tar.gz"
		hash := strings.ToLower(pair[2])
		want, ok := publishedV100[asset]
		if !ok {
			t.Errorf("scoop references unpublished asset %s", asset)
			continue
		}
		if hash != want {
			t.Errorf("scoop hash for %s = %s, want published %s", asset, hash, want)
		}
	}

	// nfpm builds the binary locally from the pinned tag; a release hash there
	// would claim a verification it cannot perform.
	nfpm := read("nfpm.yaml")
	if !strings.Contains(nfpm, "does not download") {
		t.Error("nfpm.yaml lost its no-download honesty note")
	}
	if !strings.Contains(nfpm, "version: "+nextVersion) {
		t.Error("nfpm.yaml version field is not pinned to " + nextVersion)
	}
	if got := hex64.FindAllString(nfpm, -1); len(got) != 0 {
		t.Errorf("nfpm.yaml has %d release hashes, want 0 (local build): %v", len(got), got)
	}

	// Generic guard: no channel may carry a digest absent from the fixture.
	for _, name := range files {
		for _, sum := range hex64.FindAllString(read(name), -1) {
			if !valid[strings.ToLower(sum)] {
				t.Errorf("packaging/%s has unpublished checksum %s", name, sum)
			}
		}
	}

	// winget: the three .zip repacks, each bound to its own canonical asset URL.
	winget := read("20Youssef10.golab.installer.yaml")
	if got := hex64.FindAllString(winget, -1); len(got) != 3 {
		t.Errorf("winget installer has %d SHA-256 values, want 3: %v", len(got), got)
	}
	zipPair := regexp.MustCompile(`InstallerUrl:\s*\S+/(golab_[^/\s]+\.zip)\s*\n\s*InstallerSha256:\s*([0-9a-fA-F]{64})`)
	pairs := zipPair.FindAllStringSubmatch(winget, -1)
	if len(pairs) != 3 {
		t.Fatalf("winget installer has %d URL/hash pairs, want 3", len(pairs))
	}
	for _, pair := range pairs {
		asset, hash := pair[1], strings.ToLower(pair[2])
		want, ok := publishedZips[asset]
		if !ok {
			t.Errorf("winget asset %s is not a published v%s .zip", asset, nextVersion)
			continue
		}
		if hash != want {
			t.Errorf("winget hash for %s = %s, want %s from signed checksums.txt", asset, hash, want)
		}
		if tarOnly[hash] {
			t.Errorf("winget hash for %s is a .tar.gz digest, not its .zip digest", asset)
		}
	}
	for _, line := range strings.Split(winget, "\n") {
		if strings.Contains(line, "InstallerUrl:") && !strings.HasSuffix(strings.TrimSpace(line), ".zip") {
			t.Errorf("winget asset must be a .zip: %s", strings.TrimSpace(line))
		}
	}
	if !strings.Contains(winget, "InstallerType: zip") {
		t.Error("winget installer must use InstallerType: zip")
	}
	if !strings.Contains(winget, "PortableCommandAlias: golab\n") && !strings.Contains(winget, "PortableCommandAlias: golab\r\n") {
		t.Error("winget installer is missing the golab alias")
	}
	if strings.Contains(winget, "golab-mcp") {
		t.Error("winget installer still references the removed standalone golab-mcp binary")
	}

	// Coverage: every arch each channel installs is still present.
	coverage := map[string][]string{
		"golab.rb":                         {"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64"},
		"golab.json":                       {"windows_386", "windows_amd64", "windows_arm64"},
		"20Youssef10.golab.installer.yaml": {"windows_386", "windows_amd64", "windows_arm64"},
	}
	for name, assets := range coverage {
		raw := read(name)
		ext := ".tar.gz"
		if name == "20Youssef10.golab.installer.yaml" {
			ext = ".zip"
		}
		for _, asset := range assets {
			want := "golab_" + nextVersion + "_" + asset + ext
			if !strings.Contains(raw, want) {
				t.Errorf("packaging/%s is missing asset %s", name, want)
			}
		}
	}
}

func TestPowerShellInstallScriptPolicy(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, needle := range []string{
		"Get-FileHash", "cosign verify-blob", "--certificate-identity-regexp",
		"--certificate-oidc-issuer", "checksums.txt", "20Youssef10/golab",
		// The single golab binary, opt-out skills flag and documented skill path.
		"golab.exe mcp --help", "-NoSkills", "$SkillsDir", "LOCALAPPDATA",
		"golab-skills.tar.gz", "SKILL.md", "--help",
		// PowerShell built-ins only: no curl.exe/tar.exe package requirement.
		// Downloads prefer curl.exe when present (feature-detected, never
		// required) and otherwise use the built-in HttpClient with manual
		// HTTPS-pinned redirects — Invoke-WebRequest is gone by design
		// (its automatic redirects could downgrade to plaintext).
		"System.Net.Http.HttpClientHandler", "Invoke-RestMethod", "Expand-Archive", "New-Item",
		"Expand-TarGz", "GZipStream", "ZipFile", "GetFullPath",
		"unexpected member in skills bundle", "unsafe member in skills bundle",
		// cosign >= v2.6.5 is required before verification. This is a static
		// check: no PowerShell runtime is available in this authoring env.
		"cosign >= v2.6.5", "Assert-CosignVersion", "cosign version",
		"GitVersion", "too old", "go install github.com/sigstore/cosign/v2/cmd/cosign@latest",
		"Bootstrap-Cosign", "cosign_checksums.txt", "COSIGN_VERSION",
		// F-01: the expected digest must be stripped by exact "^sha256:"
		// prefix, never by a TrimStart character set (which also strips
		// leading hex digits 2/5/6/a). BUG-01: the signed zip also carries
		// the goreleaser LICENSE/NOTICE/README/CHANGELOG files. SEC-03: TLS
		// 1.2 floor and a unique GUID verify temp dir. USTAR prefix support
		// in Expand-TarGz (field at offset 345, length 155).
		"-replace '^sha256:', ''",
		"'golab.exe', 'golab-skills.tar.gz', 'LICENSE', 'NOTICE', 'README.md', 'CHANGELOG.md'",
		"[System.Net.ServicePointManager]::SecurityProtocol",
		"[System.Net.SecurityProtocolType]::Tls12",
		"golab-verify-", "GetString($header, 345, 155)", "$prefix",
	} {
		if !strings.Contains(s, needle) {
			t.Fatalf("install.ps1 is missing %q", needle)
		}
	}
	for _, forbidden := range []string{
		"Invoke-Expression", "iex ", "curl.exe is required", "tar.exe is required",
		"http://github.com",
		"TrimStart('s','h','a','2','5','6',':')",
		"-TempDir ([System.IO.Path]::GetTempPath())",
	} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("install.ps1 contains forbidden %q", forbidden)
		}
	}
	// Windows bootstraps only the published static Windows verifier (x64,
	// emulated on ARM64); the Unix assets are pinned in install.sh instead.
	winAsset := "cosign-windows-amd64.exe"
	if !strings.Contains(s, cosignPublishedV265[winAsset]) || !strings.Contains(s, winAsset) {
		t.Errorf("install.ps1 is missing the real pinned cosign %s / %s", winAsset, cosignPublishedV265[winAsset])
	}
	if !strings.Contains(s, cosignChecksumsDigest) {
		t.Errorf("install.ps1 is missing the pinned cosign_checksums.txt digest %s", cosignChecksumsDigest)
	}
	verifyAt := strings.Index(s, "Verify-Release -ArtifactPath $artifactPath")
	extractAt := strings.Index(s, "Expand-Archive -LiteralPath")
	if verifyAt < 0 || extractAt < 0 || verifyAt > extractAt {
		t.Fatal("install.ps1 extracts before verifying the archive")
	}
}

// TestDistributionPipelineWiring pins the release/Docker contract: the
// archive must contain the single golab binary (MCP included) and the skills,
// winget's .zip must come from the same build, every published asset must be
// signed and attested, and actions must be pinned to immutable commit SHAs.
func TestDistributionPipelineWiring(t *testing.T) {
	root := filepath.Join("..", "..")
	read := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	goreleaser := read(".goreleaser.yaml")
	for _, needle := range []string{
		"main: ./cmd/golab", "ids: [golab]",
		"formats: [tar.gz]", "formats: [tar.gz, zip]",
		"scripts/make-skills-archive.sh", "golab-skills.tar.gz",
		"name_template: checksums.txt",
	} {
		if !strings.Contains(goreleaser, needle) {
			t.Errorf(".goreleaser.yaml is missing %q", needle)
		}
	}
	for _, forbidden := range []string{"main: ./cmd/golab-mcp", "binary: golab-mcp", "mcp-standalone", "golab-mcp_{{"} {
		if strings.Contains(goreleaser, forbidden) {
			t.Errorf(".goreleaser.yaml still builds a separate golab-mcp binary: %q", forbidden)
		}
	}
	release := read(filepath.Join(".github", "workflows", "release.yml"))
	for _, needle := range []string{
		"dist/golab_*.zip", `^golab_.*\.zip$`, "dist/golab_*.zip.sigstore.json",
		"cosign attest-blob", "sha256sum -c checksums.txt",
		"cosign verify-blob-attestation",
	} {
		if !strings.Contains(release, needle) {
			t.Errorf("release.yml is missing %q", needle)
		}
	}
	for _, forbidden := range []string{"golab-mcp_", "mcp_tarballs", "mcp_zips"} {
		if strings.Contains(release, forbidden) {
			t.Errorf("release.yml still references the removed standalone MCP archive: %q", forbidden)
		}
	}
	// The updater must keep ignoring the hyphenated standalone assets: its
	// anchored pattern requires `golab_` followed by a version digit.
	app := read(filepath.Join("internal", "app", "app.go"))
	if !strings.Contains(app, `^golab_v?\d+\.\d+\.\d+.*_`) {
		t.Error("internal/app updateAssetPattern lost its anchored golab_ prefix")
	}
	dockerfile := read("Dockerfile")
	for _, needle := range []string{
		"CGO_ENABLED=0", "./cmd/golab", "golab mcp --help", "/usr/share/golab/skills",
		"AS verify", "static-debian12:nonroot",
	} {
		if !strings.Contains(dockerfile, needle) {
			t.Errorf("Dockerfile is missing %q", needle)
		}
	}
	docker := read(filepath.Join(".github", "workflows", "docker.yml"))
	for _, needle := range []string{
		"contents: read", "packages: write", "provenance: mode=max",
		"ghcr.io/20youssef10/golab", "--target verify",
	} {
		if !strings.Contains(docker, needle) {
			t.Errorf("docker.yml is missing %q", needle)
		}
	}
	sha := regexp.MustCompile(`@[0-9a-f]{40}\s+# v`)
	for _, name := range []string{
		filepath.Join(".github", "workflows", "release.yml"),
		filepath.Join(".github", "workflows", "docker.yml"),
	} {
		s := read(name)
		for _, line := range strings.Split(s, "\n") {
			if strings.Contains(line, "uses:") && !sha.MatchString(line) {
				t.Errorf("%s has an unpinned action: %s", name, strings.TrimSpace(line))
			}
		}
	}

	// F-02: skill directories must keep their search bit in the archive.
	skillsScript := read(filepath.Join("scripts", "make-skills-archive.sh"))
	if !strings.Contains(skillsScript, "--mode=a+rX,u+w,go-w") {
		t.Error("make-skills-archive.sh does not use --mode=a+rX,u+w,go-w")
	}
	if strings.Contains(skillsScript, "--mode=0644") {
		t.Error("make-skills-archive.sh still forces --mode=0644 (directories lose +x)")
	}

	// F-07: the live workflow must not pass the removed --accelerator flag,
	// and the sweeper must not carry the blocking orphan TODO (reap is the
	// documented orphan path; structured `sessions --json` is a later wave).
	liveE2E := read(filepath.Join(".github", "workflows", "live-e2e.yml"))
	if strings.Contains(liveE2E, "--accelerator") {
		t.Error("live-e2e.yml still passes the nonexistent --accelerator flag")
	}
	sweeper := read(filepath.Join("scripts", "live-sweeper.sh"))
	if strings.Contains(sweeper, "TODO") {
		t.Error("live-sweeper.sh still contains TODO wording")
	}
	if !strings.Contains(sweeper, "reap") {
		t.Error("live-sweeper.sh does not mention reap for orphan cleanup")
	}

	// F-01 (AUDIT-05 Track 1): CI must smoke-test install.ps1 under pwsh so a
	// digest-normalisation regression cannot ship unseen again.
	ci := read(filepath.Join(".github", "workflows", "ci.yml"))
	for _, needle := range []string{"pwsh", "install.ps1", "ParseFile"} {
		if !strings.Contains(ci, needle) {
			t.Errorf("ci.yml is missing the pwsh install.ps1 smoke %q", needle)
		}
	}
}

// TestInstallScriptVerifyOnlyCleansBootDirOnFailure pins SEC-02: die inside
// verify_local (for example a rejected cosign signature) must not leak the
// bootstrap temp directory under TMPDIR.
func TestInstallScriptVerifyOnlyCleansBootDirOnFailure(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	if runtime.GOOS == "windows" {
		t.Skip("install.sh --verify-only requires a Unix shell")
	}
	root := filepath.Join("..", "..")
	script := filepath.Join(root, "install.sh")
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	tmpBase := filepath.Join(dir, "tmp")
	for _, d := range []string{binDir, tmpBase} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	artifact := filepath.Join(dir, "golab_1.2.3_linux_amd64.tar.gz")
	artifactBytes := []byte("fake release archive")
	if err := os.WriteFile(artifact, artifactBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(artifactBytes)
	checksums := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(checksums,
		[]byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), filepath.Base(artifact))), 0o644); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "release.sigstore.json")
	if err := os.WriteFile(bundle, []byte("bundle"), 0o644); err != nil {
		t.Fatal(err)
	}
	leaked := func() []string {
		t.Helper()
		entries, err := os.ReadDir(tmpBase)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "golab-install.") {
				names = append(names, e.Name())
			}
		}
		return names
	}
	runVerify := func(signExit int) error {
		cosignStub(t, binDir, "GitVersion: v2.6.5", "", signExit)
		cmd := exec.Command(bash, script, "--verify-only", artifact, bundle, checksums)
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TMPDIR="+tmpBase)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	}
	if err := runVerify(1); err == nil {
		t.Fatal("invalid cosign signature was accepted")
	}
	if got := leaked(); len(got) != 0 {
		t.Fatalf("verify_local leaked temp dir(s) on failure: %v", got)
	}
	if err := runVerify(0); err != nil {
		t.Fatalf("valid artifact rejected: %v", err)
	}
	if got := leaked(); len(got) != 0 {
		t.Fatalf("verify_local leaked temp dir(s) on success: %v", got)
	}
}

// F-07.2: reject_unsafe_archive_members must refuse link members before any
// extraction, on both the python3 path (authoritative tarfile type test,
// mirroring py_extract) and the tar-only path (verbose listing parse).
func TestInstallScriptRejectsLinkMembers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh member-type check requires a Unix shell")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable for tar fixture")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}

	symlinkArchive := filepath.Join(t.TempDir(), "outer.tar.gz")
	writeTarGzRaw(t, symlinkArchive, []tarEntry{
		{Name: "golab", Type: "symlink", Link: "/etc/passwd"},
	})
	regularArchive := filepath.Join(t.TempDir(), "outer.tar.gz")
	writeTarGzRaw(t, regularArchive, []tarEntry{
		{Name: "golab", Content: "cli", Exec: true},
		{Name: "golab-operations", Type: "dir"},
		{Name: "golab-operations/SKILL.md", Content: "skill"},
	})

	snippet := `source "$GOLAB_INSTALL_SCRIPT"
reject_unsafe_archive_members "$ARCHIVE"
`
	run := func(t *testing.T, pathEnv, archive string) (string, error) {
		t.Helper()
		cmd := exec.Command(bash, "-c", snippet)
		cmd.Env = append(os.Environ(), "PATH="+pathEnv, "ARCHIVE="+archive,
			"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Host PATH: python3 (when present) takes the authoritative branch,
	// otherwise the tar branch runs — either way the symlink must be refused.
	hostPath := t.TempDir() + string(os.PathListSeparator) + os.Getenv("PATH")
	if out, err := run(t, hostPath, symlinkArchive); err == nil || !strings.Contains(out, "unsafe archive member type") {
		t.Fatalf("symlink member was accepted (host PATH): %v (%s)", err, out)
	}
	if out, err := run(t, hostPath, regularArchive); err != nil {
		t.Fatalf("regular/dir members were rejected (host PATH): %v (%s)", err, out)
	}

	// Tar-only PATH (no python3): exercise the `tar -tv` parse branch.
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar unavailable for tar-only member-type check")
	}
	// GNU tar -z execs gzip from PATH, so the stripped dir needs it too
	// (BSD tar links zlib and ignores it, harmlessly).
	tarOnly := minimalBinDir(t, "tar", "gzip")
	if out, err := run(t, tarOnly, symlinkArchive); err == nil || !strings.Contains(out, "unsafe archive member type") {
		t.Fatalf("symlink member was accepted (tar only): %v (%s)", err, out)
	}
	if out, err := run(t, tarOnly, regularArchive); err != nil {
		t.Fatalf("regular/dir members were rejected (tar only): %v (%s)", err, out)
	}
}

// TestInstallScriptInstallFileFallback pins DRIFT-05: with no `install`
// command in PATH, install_file must still place an executable (0755) copy
// via the cp+chmod fallback.
func TestInstallScriptInstallFileFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh install_file fallback requires a Unix shell")
	}
	dir := minimalBinDir(t, "cp", "chmod")
	src := filepath.Join(t.TempDir(), "golab")
	if err := os.WriteFile(src, []byte("cli-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "golab")
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	cmd := exec.Command(bash, "-c", `source "$GOLAB_INSTALL_SCRIPT"
install_file "$SRC_FILE" "$DEST_FILE"
`)
	cmd.Env = append(os.Environ(), "PATH="+dir, "SRC_FILE="+src, "DEST_FILE="+dest,
		"GOLAB_INSTALL_SCRIPT="+mustAbsScript(t))
	out2, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install_file cp+chmod fallback: %v (%s)", err, out2)
	}
	st, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("installed mode = %o, want 755", st.Mode().Perm())
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "cli-bytes" {
		t.Fatalf("installed bytes = %q, want %q (%v)", got, "cli-bytes", err)
	}
}
