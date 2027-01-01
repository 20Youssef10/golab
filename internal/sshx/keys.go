package sshx

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// KeyMaterial is the result of key discovery. PublicLine is sent verbatim in
// X-Colab-Ssh-Pubkey; Signers are used by the embedded SSH client. A public-only
// identity yields no signers (the agent, if present, supplies them).
type KeyMaterial struct {
	PublicLine string
	Source     string
	Signers    []ssh.Signer
}

// HasMatchingSigner reports whether any signer in Signers signs for the
// resolved PublicLine: the signer's public key must marshal to the same
// blob as the parsed PublicLine (comments in the line are ignored). This
// is stronger than len(Signers) > 0 — it catches a .pub identity paired
// with an unrelated agent signer, which can never authenticate the
// embedded client against the advertised public key. An unparsable
// PublicLine matches nothing.
func (km KeyMaterial) HasMatchingSigner() bool {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(km.PublicLine))
	if err != nil {
		return false
	}
	want := pub.Marshal()
	for _, signer := range km.Signers {
		if signer == nil || signer.PublicKey() == nil {
			continue
		}
		if bytes.Equal(signer.PublicKey().Marshal(), want) {
			return true
		}
	}
	return false
}

const unsupportedKeyHint = "RSA keys (ssh-rsa) are not accepted by Colab; " +
	"generate an Ed25519 key with `ssh-keygen -t ed25519` and re-run with --identity."

// PublicKeyType returns the accepted key-type token at the start of line, or
// ErrUnsupportedKeyType for RSA and unknown algorithms. It does not otherwise
// validate the base64 body: upstream sends the line verbatim and lets the
// server validate it.
func PublicKeyType(line string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return "", fmt.Errorf("%w: empty public key", ErrUnsupportedKeyType)
	}
	typ := fields[0]
	switch typ {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return typ, nil
	case ssh.KeyAlgoRSA:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedKeyType, unsupportedKeyHint)
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedKeyType, typ)
	}
}

// passphraseTTYHook reports whether passphrase prompts may be shown on w.
// Test seam; production code requires a real terminal file.
var passphraseTTYHook = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// readPassphraseHook reads a passphrase without echo. Test seam; production
// code (nil) uses term.ReadPassword on stdin.
var readPassphraseHook func() ([]byte, error)

// signerFromPrivateKey parses b, prompting for a passphrase on a TTY warns-to
// writer when the key is passphrase-protected (BUG-09). It reports
// ([signer], true) on success and (nil, false) when no signer could be
// obtained: unparsable key, no TTY (non-interactive), or a failed prompt.
// The passphrase itself is never written anywhere.
func signerFromPrivateKey(b []byte, warn io.Writer, path string) (ssh.Signer, bool) {
	signer, err := ssh.ParsePrivateKey(b)
	if err == nil {
		return signer, true
	}
	var missing *ssh.PassphraseMissingError
	if !errors.As(err, &missing) {
		return nil, false
	}
	if !passphraseTTYHook(warn) {
		return nil, false
	}
	fmt.Fprintf(warn, "Enter passphrase for %s: ", path)
	read := readPassphraseHook
	if read == nil {
		read = func() ([]byte, error) { return term.ReadPassword(int(os.Stdin.Fd())) }
	}
	pass, readErr := read()
	fmt.Fprintln(warn)
	if readErr != nil {
		return nil, false
	}
	signer, err = ssh.ParsePrivateKeyWithPassphrase(b, pass)
	if err != nil {
		return nil, false
	}
	return signer, true
}

// ResolveKey implements the documented discovery order (ADR-005):
// --identity → ssh-agent → ~/.ssh/id_ed25519 → id_ecdsa.
// Private-key permission warnings are written to os.Stderr.
func ResolveKey(identity string) (KeyMaterial, error) {
	return ResolveKeyWithWriter(identity, os.Stderr)
}

// ResolveKeyWithWriter is ResolveKey with a caller-supplied destination for
// private-key permission warnings; a nil writer falls back to os.Stderr.
//
// Trade-off on private-key permissions (BE-41): a key file that is group- or
// other-accessible is warned about (warnLooseKeyPerms), never refused, and
// discovery follows symlinks (os.Stat). This is deliberately weaker than
// OpenSSH, which rejects such keys. golab only reads the key to sign this
// process's SSH handshake; the private key is never copied, written
// elsewhere or transmitted (only the public line reaches Colab), so a loose
// mode exposes nothing through golab that the local filesystem does not
// already expose. Refusing would break legitimate shared-home and
// network-mounted setups, and on Windows the mode bits do not reflect the
// real access control at all (see loosePermWarningsEnabled). The warning
// names the file and the chmod that fixes it; heed it on a multi-user
// machine.
func ResolveKeyWithWriter(identity string, warn io.Writer) (KeyMaterial, error) {
	if warn == nil {
		warn = os.Stderr
	}
	if identity != "" {
		return resolveIdentity(identity, warn)
	}
	// Agent keys come before key files, matching ADR-005.
	if signers := agentSigners(); len(signers) > 0 {
		line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signers[0].PublicKey())))
		if _, err := PublicKeyType(line); err == nil {
			return KeyMaterial{PublicLine: line, Source: "agent", Signers: signers}, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return KeyMaterial{}, fmt.Errorf("%w: home directory: %w", ErrNoSSHKey, err)
	}
	for _, name := range []string{"id_ed25519", "id_ecdsa"} {
		priv := filepath.Join(home, ".ssh", name)
		pub := priv + ".pub"
		if info, err := os.Stat(priv); err == nil && !info.IsDir() {
			warnLooseKeyPerms(warn, priv, info.Mode())
			line, err := DerivePublicLine(priv)
			if err != nil {
				return KeyMaterial{}, err
			}
			km := KeyMaterial{PublicLine: line, Source: name}
			b, err := mustRead(priv)
			if err != nil {
				return KeyMaterial{}, err
			}
			if signer, ok := signerFromPrivateKey(b, warn, priv); ok {
				km.Signers = append(km.Signers, signer)
				return km, nil
			}
			if agents := agentSigners(); len(agents) > 0 {
				km.Signers = append(km.Signers, agents...)
				return km, nil
			}
			// BUG-09: nothing can sign with this key (e.g. passphrase-
			// protected with no TTY and no agent). Continue discovery to
			// the next default key instead of returning a signer-less
			// KeyMaterial silently.
			continue
		}
		if info, err := os.Stat(pub); err == nil && !info.IsDir() {
			b, err := mustRead(pub)
			if err != nil {
				return KeyMaterial{}, err
			}
			line := strings.TrimSpace(string(b))
			if line == "" {
				continue
			}
			if _, err := PublicKeyType(line); err != nil {
				return KeyMaterial{}, err
			}
			return KeyMaterial{
				PublicLine: line, Source: name, Signers: agentSigners(),
			}, nil
		}
	}
	return KeyMaterial{}, fmt.Errorf("%w: no SSH public key found in ~/.ssh/. "+
		"Run `ssh-keygen -t ed25519` to generate one, or pass --identity", ErrNoSSHKey)
}

func resolveIdentity(identity string, warn io.Writer) (KeyMaterial, error) {
	expanded, err := expandHome(identity)
	if err != nil {
		return KeyMaterial{}, &KeyError{
			Path:   identity,
			Reason: "the home directory is unknown, so ~ cannot be expanded (" + err.Error() + ").",
			Err:    err,
		}
	}
	var privPath, pubPath string
	if strings.HasSuffix(strings.ToLower(expanded), ".pub") {
		pubPath = expanded
		privPath = strings.TrimSuffix(expanded, filepath.Ext(expanded))
	} else {
		privPath = expanded
		pubPath = expanded + ".pub"
	}
	if b, err := os.ReadFile(pubPath); err == nil {
		if line := strings.TrimSpace(string(b)); line != "" {
			if _, err := PublicKeyType(line); err != nil {
				return KeyMaterial{}, err
			}
			km := KeyMaterial{PublicLine: line, Source: "identity", Signers: agentSigners()}
			// A private key alongside the .pub is preferred for signing.
			if info, err := os.Stat(privPath); err == nil {
				warnLooseKeyPerms(warn, privPath, info.Mode())
				b, err := mustRead(privPath)
				if err != nil {
					return KeyMaterial{}, err
				}
				if signer, ok := signerFromPrivateKey(b, warn, privPath); ok {
					km.Signers = append([]ssh.Signer{signer}, km.Signers...)
				}
			}
			return km, nil
		}
	}
	if info, err := os.Stat(privPath); err == nil {
		warnLooseKeyPerms(warn, privPath, info.Mode())
		line, err := DerivePublicLine(privPath)
		if err != nil {
			return KeyMaterial{}, err
		}
		km := KeyMaterial{PublicLine: line, Source: "identity"}
		b, err := mustRead(privPath)
		if err != nil {
			return KeyMaterial{}, err
		}
		if signer, ok := signerFromPrivateKey(b, warn, privPath); ok {
			km.Signers = append(km.Signers, signer)
		} else {
			km.Signers = append(km.Signers, agentSigners()...)
		}
		return km, nil
	}
	if _, err := os.Stat(expanded); err != nil {
		return KeyMaterial{}, &KeyError{Path: expanded, Reason: "file not found."}
	}
	return KeyMaterial{}, &KeyError{Path: expanded, Reason: "no public key could be derived."}
}

// loosePermWarningsEnabled reports whether mode bits are a meaningful access
// signal on this OS. Windows reports 0666 for regular files regardless of
// chmod and governs access through ACLs, so warning there is a false positive
// that only floods the log.
func loosePermWarningsEnabled(goos string) bool {
	return goos != "windows"
}

// warnLooseKeyPerms warns without refusing the key: group/other-accessible
// private keys are an information-disclosure risk, but refusing them would
// break legitimate shared-home setups.
func warnLooseKeyPerms(w io.Writer, path string, mode os.FileMode) {
	if !loosePermWarningsEnabled(runtime.GOOS) || mode.Perm()&0o077 == 0 {
		return
	}
	fmt.Fprintf(w, "[colab] warning: private key %s has mode %04o (group/other can access it); "+
		"run `chmod 600 %s` to restrict access\n", path, mode.Perm(), path)
}

// mustRead reads a key file and reports failures as a typed *KeyError instead
// of silently returning nil bytes.
func mustRead(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, &KeyError{Path: path, Reason: "unable to read key file.", Err: err}
	}
	return b, nil
}

// expandHome resolves a leading "~" to the current user's home directory, so
// "~" and "~/..." work as --identity values. It reports an error when the
// home directory is unknown rather than dropping the "~": that would turn
// "~/key" into the relative path "key", resolved against the working
// directory and reported as a misleading "file not found".
func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p, nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if p == "~" {
		return h, nil
	}
	return filepath.Join(h, p[2:]), nil
}

// DerivePublicLine derives the public-key line natively from a private key —
// no ssh-keygen subprocess (ADR-005). It handles OpenSSH's native format
// (including bcrypt-encrypted keys, whose public blob is stored in cleartext),
// PKCS#8 and SEC1 EC keys.
func DerivePublicLine(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", &KeyError{Path: path, Reason: "file not found."}
	}
	pub, err := publicKeyFromPrivateBytes(b)
	if err != nil {
		return "", &KeyError{Path: path, Reason: err.Error(), Err: err}
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	if _, err := PublicKeyType(strings.Fields(line)[0]); err != nil {
		return "", &KeyError{Path: path, Reason: err.Error(), Err: err}
	}
	return line, nil
}

func publicKeyFromPrivateBytes(b []byte) (ssh.PublicKey, error) {
	trimmed := strings.TrimSpace(string(b))
	if strings.HasPrefix(trimmed, "ssh-") || strings.HasPrefix(trimmed, "ecdsa-") {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmed))
		return pub, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("not a recognised private key file")
	}
	switch block.Type {
	case "OPENSSH PRIVATE KEY":
		return opensshPublicBlob(block.Bytes)
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		if _, ok := k.(*rsa.PrivateKey); ok {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedKeyType, unsupportedKeyHint)
		}
		return ssh.NewPublicKey(k)
	case "EC PRIVATE KEY":
		k, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		return ssh.NewPublicKey(k)
	case "RSA PRIVATE KEY":
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedKeyType, unsupportedKeyHint)
	default:
		return nil, fmt.Errorf("unsupported PEM block %q", block.Type)
	}
}

// opensshPublicBlob extracts the public key from the "openssh-key-v1" header.
// The nkeys public blobs are stored unencrypted even when the private section
// is protected by bcrypt, so no passphrase is needed for the header.
func opensshPublicBlob(b []byte) (ssh.PublicKey, error) {
	magic := []byte("openssh-key-v1\x00")
	if len(b) < len(magic) || string(b[:len(magic)]) != string(magic) {
		return nil, errors.New("bad OpenSSH private key magic")
	}
	off := len(magic)
	if _, err := sshReadString(b, &off); err != nil { // ciphername
		return nil, err
	}
	if _, err := sshReadString(b, &off); err != nil { // kdfname
		return nil, err
	}
	if _, err := sshReadString(b, &off); err != nil { // kdfoptions
		return nil, err
	}
	if off+4 > len(b) {
		return nil, io.ErrUnexpectedEOF
	}
	n := binary.BigEndian.Uint32(b[off : off+4])
	off += 4
	if n < 1 {
		return nil, errors.New("OpenSSH key has no public key")
	}
	blob, err := sshReadString(b, &off)
	if err != nil {
		return nil, err
	}
	pub, err := ssh.ParsePublicKey(blob)
	if err != nil {
		return nil, err
	}
	if _, err := PublicKeyType(strings.Fields(string(ssh.MarshalAuthorizedKey(pub)))[0]); err != nil {
		return nil, err
	}
	return pub, nil
}

func sshReadString(b []byte, off *int) ([]byte, error) {
	if *off+4 > len(b) {
		return nil, io.ErrUnexpectedEOF
	}
	n := int(binary.BigEndian.Uint32(b[*off : *off+4]))
	*off += 4
	if n < 0 || *off+n > len(b) {
		return nil, io.ErrUnexpectedEOF
	}
	out := b[*off : *off+n]
	*off += n
	return out, nil
}

// agentSigners returns the agent's usable signers. dialSystemAgentSigners is
// build-tagged so Windows can also consult the named pipe and Pageant.
// agentSignersHook is a test seam; production code always leaves it nil.
var agentSignersHook func() []ssh.Signer

// agentSignersTimeout bounds the initial agent Signers() round trip (E3):
// a wedged agent endpoint that accepts the connection but never replies
// must not hang key resolution forever (P3-2) — the dial timeout alone only
// bounds connection establishment. It is a test seam (tests shorten it);
// production code uses the 5 s default. The Unix dialer applies it as a
// read deadline cleared after a successful list, the Windows dialer races
// the list against it and closes the pipe on timeout.
var agentSignersTimeout = 5 * time.Second

// agentSignersCache caches the agent connection for the process lifetime
// by default (E3). ResolveKey may ask for agent signers up to three times
// per call; dialing SSH_AUTH_SOCK each time leaked one descriptor per
// call. OpenSSH itself keeps one connection open, and the agent's key set
// does not change during a single CLI invocation, so the CLI never closes
// the cache; tests and future embedders release it with
// CloseAgentSigners, after which the next resolution re-dials. loaded
// distinguishes "not yet dialled" from "dialled, no usable signers" (the
// old sync.Once semantics).
var agentSignersCache struct {
	mu      sync.Mutex
	signers []ssh.Signer
	closer  io.Closer
	loaded  bool
}

// CloseAgentSigners releases the cached agent connection, if any, and
// clears the cache so the next agentSigners call re-dials. It is an
// internal seam for tests and future embedders: the CLI keeps the
// process-lifetime default and does not call it. Safe to call when
// nothing is cached and safe to call repeatedly.
//
// No-concurrent-close contract (P3-7): signers handed out by agentSigners
// are copies of the cache slice, but the signer values themselves still
// share the one cached agent connection. Callers must therefore not call
// CloseAgentSigners while any holder may still sign — closing under a
// live holder breaks its subsequent Sign calls — and holders must not
// sign after a close. Quiesce all holders first (tests and embedders own
// this lifecycle; the CLI never closes). The copy returned by
// agentSigners protects the cache slice from caller mutation; it does
// not make concurrent close safe.
func CloseAgentSigners() {
	agentSignersCache.mu.Lock()
	closer := agentSignersCache.closer
	agentSignersCache.signers = nil
	agentSignersCache.closer = nil
	agentSignersCache.loaded = false
	agentSignersCache.mu.Unlock()
	if closer != nil {
		_ = closer.Close()
	}
}

// suppressAgentForTest reports whether the test-only COLAB_TEST_AGENT control
// is active. It requires a Go test binary ("test.v"): an ambient environment
// variable must not be able to flip agent behaviour in a release binary
// (§4.11). COLAB_TESTING is deliberately not an escape hatch here, matching
// allowedTokenURI's release-build-only rule.
func suppressAgentForTest() bool {
	if flag.CommandLine.Lookup("test.v") == nil {
		return false
	}
	return os.Getenv("COLAB_TEST_AGENT") == "0"
}

func agentSigners() []ssh.Signer {
	if agentSignersHook != nil {
		return append([]ssh.Signer(nil), agentSignersHook()...)
	}
	if suppressAgentForTest() {
		return nil
	}
	agentSignersCache.mu.Lock()
	defer agentSignersCache.mu.Unlock()
	// P3-7: hand out a copy of the slice, never the cache's own backing
	// array — a caller mutating (sorting, nil-ing, appending into spare
	// capacity) the returned slice must not corrupt the process-lifetime
	// cache other holders see. The signer values still share the cached
	// agent connection; see CloseAgentSigners for the no-concurrent-close
	// contract that copy alone cannot provide.
	if agentSignersCache.loaded {
		return append([]ssh.Signer(nil), agentSignersCache.signers...)
	}
	signers, closer := dialAgentSigners()
	agentSignersCache.signers = signers
	agentSignersCache.closer = closer
	agentSignersCache.loaded = true
	return append([]ssh.Signer(nil), signers...)
}

// dialAgentSigners dials the system agent once and filters to supported
// key types. The returned closer releases the agent connection (the
// signers retain it for later signing); it is nil when no usable signer
// was obtained, in which case any dialled connection has already been
// closed by the platform dialer or is closed here.
func dialAgentSigners() ([]ssh.Signer, io.Closer) {
	raw, closer := dialSystemAgentSigners()
	var out []ssh.Signer
	for _, s := range raw {
		line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))
		if _, err := PublicKeyType(line); err == nil {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		if closer != nil {
			_ = closer.Close()
		}
		return nil, nil
	}
	return out, closer
}
