package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/contents"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/nb"
	"github.com/20Youssef10/golab/internal/platform"
)

const syncManifestSchema = "golab/sync/1"

type syncFile struct {
	Path string // slash-separated relative path
	Hash string
	Size int64
	Mod  time.Time
}

type syncManifest struct {
	Schema  string            `json:"schema"`
	Session string            `json:"session"`
	Remote  string            `json:"remote"`
	Files   map[string]string `json:"files"`
	// Meta carries the size/last-modified observed when a hash was recorded,
	// so a later collectRemote can skip re-hashing a remote file whose
	// metadata is unchanged. Additive within golab/sync/1: manifests
	// written before Meta existed load with an empty map and simply miss
	// the pre-check (hashes are always recomputed then).
	Meta map[string]syncMeta `json:"meta,omitempty"`
}

// syncMeta is the metadata half of a manifest entry (see syncManifest.Meta).
type syncMeta struct {
	Size int64  `json:"size"`
	Mod  string `json:"mod,omitempty"` // RFC3339Nano; empty = unknown
}

func (m syncMeta) modTime() (time.Time, bool) {
	if m.Mod == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, m.Mod)
	return t, err == nil
}

func metaOf(f syncFile) syncMeta {
	meta := syncMeta{Size: f.Size}
	if !f.Mod.IsZero() {
		meta.Mod = f.Mod.Format(time.RFC3339Nano)
	}
	return meta
}

type syncAction struct {
	Kind   string // upload | download | delete-remote | delete-local | skip
	Path   string
	Reason string
}

// NewSyncCommand builds the file synchroniser. It is one-shot by design — the
// command authenticates, works and exits — and never spawns a daemon; the
// bounded `--watch` polling loop is layered on top of this RunE by
// addWatchToSync (tier3_register.go), which re-runs the same one-shot.
func NewSyncCommand() *cobra.Command {
	var direction, session string
	var dryRun, apply, allowDelete, diff, includeOutputs bool
	cmd := &cobra.Command{
		Use:   "sync LOCAL REMOTE",
		Short: "One-shot bidirectional file sync with conflict detection",
		Long: "Sync a local directory with a VM directory. Remote paths use Linux " +
			"path semantics; local paths use host semantics. Dry-run is the default; " +
			"pass --apply to write. Conflicts fail instead of overwriting. " +
			"--diff compares two notebooks with outputs stripped by default.",
		Args: exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch direction {
			case "up", "down", "both":
			default:
				return usagef("[colab] sync: --direction must be up, down or both")
			}
			if err := validateSessionName(session); err != nil {
				return err
			}
			remote, err := cleanRemotePath(args[1])
			if err != nil {
				return usagef("[colab] sync: remote path: %v", err)
			}
			if strings.TrimSpace(args[0]) == "" {
				return usagef("[colab] sync: LOCAL must be a directory")
			}
			// "." is a perfectly good LOCAL (the current directory);
			// filepath.Clean keeps it as ".". --diff compares files, so
			// the directory requirement only applies to a real sync.
			local := filepath.Clean(args[0])
			if !diff {
				if info, err := os.Stat(local); err != nil || !info.IsDir() {
					return usagef("[colab] sync: LOCAL must be a directory")
				}
			}
			d := depsOf(cmd)
			s, err := d.ResolveSession(cmd.Context(), session)
			if err != nil {
				return err
			}
			client, err := d.ContentsFor(s)
			if err != nil {
				return err
			}
			if diff {
				return syncNotebookDiff(cmd.Context(), d, client, local, remote, includeOutputs)
			}
			return runSync(cmd.Context(), d, client, s.Name, local, remote,
				syncOptions{direction: direction, dryRun: dryRun && !apply,
					allowDelete: allowDelete})
		},
	}
	cmd.Flags().StringVarP(&session, "session", "s", "", "Session name")
	cmd.Flags().StringVar(&direction, "direction", "both", "Sync direction: up, down or both")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "Print the plan without writing (default)")
	cmd.Flags().BoolVar(&apply, "apply", false, "Perform the planned changes")
	cmd.Flags().BoolVar(&allowDelete, "delete", false, "Allow deletions of files missing on the other side")
	cmd.Flags().BoolVar(&diff, "diff", false, "Compare two notebooks (LOCAL and REMOTE are files)")
	cmd.Flags().BoolVar(&includeOutputs, "include-outputs", false, "Keep notebook outputs and execution counts in --diff")
	return cmd
}

// RegisterSyncCommands adds `sync` to the root command tree.
func RegisterSyncCommands(root *cobra.Command) { root.AddCommand(NewSyncCommand()) }

type syncOptions struct {
	direction   string
	dryRun      bool
	allowDelete bool
}

func cleanRemotePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("empty path")
	}
	clean := path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if clean == "." || clean == "/" || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("path %q escapes the VM workspace", p)
	}
	return clean, nil
}

// --- .golabignore ------------------------------------------------------------
//
// `golab init` scaffolds .golabignore in the sync root; sync must actually
// enforce it (AUDIT-05 P2.1). The semantics are a deliberate gitignore-lite
// subset covering the scaffolded patterns plus the common forms users add:
//
//   - blank lines and lines starting with '#' are ignored;
//   - a trailing '/' makes the pattern match directories only;
//   - a pattern without '/' matches any single path component (so "*.pyc"
//     and ".venv/" apply at every depth);
//   - a pattern with '/' (or a leading '/') is anchored at the sync root;
//   - "**" as a whole segment matches zero or more path segments;
//   - a leading '!' negates; the last matching pattern decides;
//   - matching a directory excludes everything beneath it.
//
// There is no existing ignore matcher in the repo to reuse (only the
// scaffold text in init.go), so this lives with sync, its only consumer.

type ignorePattern struct {
	pattern  string // cleaned: no leading '/', no trailing '/'
	negated  bool
	dirOnly  bool
	anchored bool
}

type golabIgnore struct {
	patterns []ignorePattern
}

func parseGolabIgnore(content []byte) *golabIgnore {
	g := &golabIgnore{}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := ignorePattern{}
		if strings.HasPrefix(line, "!") {
			p.negated = true
			line = strings.TrimSpace(line[1:])
		}
		if strings.HasSuffix(line, "/") {
			p.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			p.anchored = true
			line = strings.TrimPrefix(line, "/")
		}
		if strings.Contains(line, "/") {
			p.anchored = true
		}
		if line == "" {
			continue
		}
		p.pattern = line
		g.patterns = append(g.patterns, p)
	}
	return g
}

// defaultSyncIgnore is the built-in deny-list applied when the sync root
// has no .golabignore: a fresh clone synced with "." (or any tree never
// `golab init`ed) must not silently upload VCS internals, virtualenvs or
// credential-shaped files (.env, *.pem, key material) to the VM. Keep this
// in step with the scaffold in init.go (initGolabIgnore).
const defaultSyncIgnore = `.git/
.venv/
venv/
__pycache__/
*.pyc
.ipynb_checkpoints/
node_modules/
dist/
*_output.ipynb
.env
.env.*
*.pem
*.key
id_rsa*
id_ed25519*
id_ecdsa*
id_dsa*
.aws/
.ssh/
`

// loadGolabIgnore reads <root>/.golabignore. A missing file is not an
// error: the built-in deny-list above applies instead of ignoring nothing,
// so an uninitialised tree cannot leak .git/ or .env-class secrets by
// default. An existing (even empty) .golabignore is honoured as written.
func loadGolabIgnore(root string) (*golabIgnore, error) {
	b, err := os.ReadFile(filepath.Join(root, ".golabignore"))
	if os.IsNotExist(err) {
		return parseGolabIgnore([]byte(defaultSyncIgnore)), nil
	}
	if err != nil {
		return nil, err
	}
	return parseGolabIgnore(b), nil
}

func (g *golabIgnore) hasNegation() bool {
	if g == nil {
		return false
	}
	for _, p := range g.patterns {
		if p.negated {
			return true
		}
	}
	return false
}

// ignored reports whether the slash-separated relative path rel (a file, or
// a directory when isDir) is excluded. The last matching pattern decides.
func (g *golabIgnore) ignored(rel string, isDir bool) bool {
	if g == nil || len(g.patterns) == 0 {
		return false
	}
	rel = strings.TrimPrefix(path.Clean(rel), "./")
	if rel == "." || rel == "" {
		return false
	}
	ignored := false
	for _, p := range g.patterns {
		if p.matches(rel, isDir) {
			ignored = !p.negated
		}
	}
	return ignored
}

func (p ignorePattern) matches(rel string, isDir bool) bool {
	segs := strings.Split(rel, "/")
	patSegs := strings.Split(p.pattern, "/")
	if p.anchored {
		// The pattern may match the path itself or any parent directory
		// prefix; matching a directory excludes everything beneath it.
		for k := 1; k <= len(segs); k++ {
			if p.dirOnly && k == len(segs) && !isDir {
				continue
			}
			if matchIgnoreSegments(patSegs, segs[:k]) {
				return true
			}
		}
		return false
	}
	// Unanchored: a single-segment pattern matched against each component.
	// A dir-only pattern only matches a component that is a directory:
	// every component but a file's last, or the last when isDir.
	for i, seg := range segs {
		if p.dirOnly && i == len(segs)-1 && !isDir {
			continue
		}
		if ok, _ := path.Match(p.pattern, seg); ok {
			return true
		}
	}
	return false
}

// matchIgnoreSegments matches whole path segments, with "**" consuming
// zero or more segments.
func matchIgnoreSegments(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if matchIgnoreSegments(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], segs[0])
	if err != nil || !ok {
		return false
	}
	return matchIgnoreSegments(pat[1:], segs[1:])
}

func collectLocal(ctx context.Context, root string, ign *golabIgnore) (map[string]syncFile, error) {
	out := map[string]syncFile{}
	err := filepath.WalkDir(root, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			// Prune ignored directories (unless a negation pattern might
			// re-include something beneath them; file-level checks below
			// still apply then).
			if rel != "." && ign.ignored(rel, true) && !ign.hasNegation() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if ign.ignored(rel, false) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		// #nosec G122 -- p comes from filepath.WalkDir on a validated local
		// root; symlinks are skipped above and rel is containment-checked below.
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		out[rel] = syncFile{Path: rel, Hash: hex.EncodeToString(h.Sum(nil)), Size: info.Size(), Mod: info.ModTime()}
		return nil
	})
	return out, err
}

func collectRemote(ctx context.Context, client contents.Client, remote string, base syncManifest, ign *golabIgnore) (map[string]syncFile, error) {
	out := map[string]syncFile{}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > contents.MaxRecursionDepth {
			return fmt.Errorf("sync: remote tree deeper than %d levels at %s", contents.MaxRecursionDepth, dir)
		}
		model, err := client.List(ctx, dir)
		if err != nil {
			return err
		}
		for _, entry := range model.Entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := strings.TrimSuffix(entry.Name, "/")
			if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
				continue
			}
			child, err := cleanRemotePath(path.Join(dir, name))
			if err != nil {
				continue
			}
			rel := strings.TrimPrefix(child, remote+"/")
			if entry.Type == "directory" {
				// Recurse: nested remote files (uploaded by an earlier
				// sync's sub/ writes) must be visible to later runs.
				if ign.ignored(rel, true) && !ign.hasNegation() {
					continue
				}
				if err := walk(child, depth+1); err != nil {
					return err
				}
				continue
			}
			if ign.ignored(rel, false) {
				continue
			}
			sf, err := syncRemoteFileHash(ctx, client, child, rel, entry, base)
			if err != nil {
				return err
			}
			out[rel] = sf
		}
		return nil
	}
	if err := walk(remote, 0); err != nil {
		return nil, err
	}
	return out, nil
}

// countingHashWriter hashes streamed content without retaining it.
type countingHashWriter struct {
	h hash.Hash
	n int64
}

func (w *countingHashWriter) Write(p []byte) (int, error) {
	n, err := w.h.Write(p)
	w.n += int64(n)
	return n, err
}

// syncRemoteFileHash returns the syncFile for one remote file. When the
// listing entry carries both size and last-modified and they match the
// manifest metadata recorded with the baseline hash, the hash is reused
// and the file is not downloaded at all. In every other case — changed
// size, changed (or unknown) modification time, no baseline — the content
// is streamed through the hash so correctness never depends on metadata
// the server may not provide.
func syncRemoteFileHash(ctx context.Context, client contents.Client, remotePath, rel string, entry contents.Model, base syncManifest) (syncFile, error) {
	if baseline, ok := base.Files[rel]; ok && baseline != "" &&
		entry.Size != nil && entry.LastModified != nil {
		if meta, ok := base.Meta[rel]; ok && meta.Size == *entry.Size {
			if mod, ok := meta.modTime(); ok && mod.Equal(*entry.LastModified) {
				return syncFile{Path: rel, Hash: baseline, Size: *entry.Size, Mod: *entry.LastModified}, nil
			}
		}
	}
	h := sha256.New()
	hw := &countingHashWriter{h: h}
	model, err := client.ReadStream(ctx, remotePath, hw)
	if err != nil {
		return syncFile{}, err
	}
	sf := syncFile{Path: rel, Hash: hex.EncodeToString(h.Sum(nil)), Size: hw.n}
	if model != nil {
		if model.Size != nil {
			sf.Size = *model.Size
		}
		if model.LastModified != nil {
			sf.Mod = *model.LastModified
		}
	}
	if entry.Size != nil && sf.Size == 0 {
		sf.Size = *entry.Size
	}
	if sf.Mod.IsZero() && entry.LastModified != nil {
		sf.Mod = *entry.LastModified
	}
	return sf, nil
}

func syncManifestPath(session, remote string) (string, error) {
	dir, err := platform.CacheDir()
	if err != nil {
		return "", err
	}
	key := sha256Hex([]byte(session + "\x00" + remote))
	return filepath.Join(dir, "sync-"+key+".json"), nil
}

func loadSyncManifest(ctx context.Context, path string) (syncManifest, error) {
	empty := syncManifest{Schema: syncManifestSchema, Files: map[string]string{}, Meta: map[string]syncMeta{}}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	var m syncManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return empty, fmt.Errorf("%w: %s", stateCorrupt{}, logx.Redact(err.Error()))
	}
	if m.Files == nil {
		m.Files = map[string]string{}
	}
	if m.Meta == nil {
		m.Meta = map[string]syncMeta{}
	}
	return m, nil
}

// stateCorrupt is a local typed error; it never carries file contents.
type stateCorrupt struct{}

func (stateCorrupt) Error() string { return "corrupt sync manifest" }

func saveSyncManifest(ctx context.Context, path string, m syncManifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	// Atomic replace (temp + rename, never pre-deleted) so a crash or a
	// concurrent reader can never observe a torn manifest; this runs after
	// every applied action, so durability matters on the partial-failure
	// path too.
	tmp, err := os.CreateTemp(dir, ".golab-sync-manifest-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return platform.ReplaceAtomic(tmpPath, path)
}

func planSync(local, remote map[string]syncFile, base map[string]string, opts syncOptions) ([]syncAction, bool) {
	keys := map[string]bool{}
	for k := range local {
		keys[k] = true
	}
	for k := range remote {
		keys[k] = true
	}
	for k := range base {
		keys[k] = true
	}
	ordered := make([]string, 0, len(keys))
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)
	actions := []syncAction{}
	conflict := false
	for _, k := range ordered {
		l, lok := local[k]
		r, rok := remote[k]
		old := base[k]
		switch {
		case lok && rok:
			switch {
			case old != "" && l.Hash != old && r.Hash != old:
				conflict = true
				actions = append(actions, syncAction{Kind: "conflict", Path: k,
					Reason: "both sides changed since the last sync (local " + l.Hash[:8] + ", remote " + r.Hash[:8] + ")"})
			case l.Hash == r.Hash:
				actions = append(actions, syncAction{Kind: "skip", Path: k, Reason: "already in sync"})
			case opts.direction == "up" || (opts.direction == "both" && old != "" && r.Hash == old):
				actions = append(actions, syncAction{Kind: "upload", Path: k})
			case opts.direction == "down" || (opts.direction == "both" && old != "" && l.Hash == old):
				actions = append(actions, syncAction{Kind: "download", Path: k})
			default:
				conflict = true
				actions = append(actions, syncAction{Kind: "conflict", Path: k, Reason: "both sides differ with no baseline"})
			}
		case lok && !rok:
			if old != "" && l.Hash == old {
				// No local change since the baseline; a missing remote entry
				// is treated as a listing artifact, never re-uploaded.
				actions = append(actions, syncAction{Kind: "skip", Path: k, Reason: "unchanged since last sync"})
			} else if opts.direction == "down" {
				if opts.allowDelete {
					actions = append(actions, syncAction{Kind: "delete-local", Path: k, Reason: "not present remotely"})
				} else {
					actions = append(actions, syncAction{Kind: "skip", Path: k, Reason: "not present remotely; pass --delete to remove"})
				}
			} else {
				actions = append(actions, syncAction{Kind: "upload", Path: k})
			}
		case !lok && rok:
			if old != "" && r.Hash == old {
				actions = append(actions, syncAction{Kind: "skip", Path: k, Reason: "unchanged since last sync"})
			} else if opts.direction == "up" {
				if opts.allowDelete {
					actions = append(actions, syncAction{Kind: "delete-remote", Path: k, Reason: "not present locally"})
				} else {
					actions = append(actions, syncAction{Kind: "skip", Path: k, Reason: "not present locally; pass --delete to remove"})
				}
			} else {
				actions = append(actions, syncAction{Kind: "download", Path: k})
			}
		}
	}
	return actions, conflict
}

func runSync(ctx context.Context, d *app.Deps, client contents.Client,
	session, localRoot, remote string, opts syncOptions) error {
	manifestPath, err := syncManifestPath(session, remote)
	if err != nil {
		return err
	}
	manifest, err := loadSyncManifest(ctx, manifestPath)
	if err != nil {
		return errors.New("sync: " + err.Error())
	}
	ign, err := loadGolabIgnore(localRoot)
	if err != nil {
		return errors.New("sync: " + err.Error())
	}
	localFiles, err := collectLocal(ctx, localRoot, ign)
	if err != nil {
		return err
	}
	remoteFiles, err := collectRemote(ctx, client, remote, manifest, ign)
	if err != nil {
		return err
	}
	actions, conflict := planSync(localFiles, remoteFiles, manifest.Files, opts)
	for _, a := range actions {
		if opts.dryRun {
			fmt.Fprintf(d.Stdout, "[sync] would %s %s (%s)\n", a.Kind, a.Path, a.Reason)
		} else {
			fmt.Fprintf(d.Stdout, "[sync] %s %s\n", a.Kind, a.Path)
		}
	}
	if conflict {
		return errors.New("sync: conflicts detected; nothing was changed")
	}
	if opts.dryRun {
		return nil
	}
	newHashes := map[string]string{}
	for k, v := range manifest.Files {
		newHashes[k] = v
	}
	newMeta := map[string]syncMeta{}
	for k, v := range manifest.Meta {
		newMeta[k] = v
	}
	// Checkpoint after every applied action: if a later action fails, the
	// on-disk baseline already reflects exactly the mutations that
	// succeeded, so a retry resumes instead of reporting false conflicts
	// against a stale manifest.
	checkpoint := func() error {
		manifest.Schema, manifest.Session, manifest.Remote, manifest.Files, manifest.Meta =
			syncManifestSchema, session, remote, newHashes, newMeta
		return saveSyncManifest(ctx, manifestPath, manifest)
	}
	if err := applySyncWithCheckpoint(ctx, client, localRoot, remote, actions, localFiles, remoteFiles, newHashes, newMeta, checkpoint); err != nil {
		return exitCausef(1, err, "[colab] sync: %s", logx.Redact(err.Error()))
	}
	return checkpoint()
}

// syncPathEscape is the typed rejection for an action whose local target
// resolves outside the sync root. It never carries file contents.
type syncPathEscape struct {
	root string
	path string
}

func (e *syncPathEscape) Error() string {
	return fmt.Sprintf("path %q escapes local root %q", e.path, e.root)
}

// syncLocalTarget resolves a slash-separated action path against localRoot and
// asserts the result stays inside it. Checking the Rel result catches both a
// '..' escape and an absolute target. Absolute inputs are rejected up front:
// IsAbs handles native forms ("/x" on Unix, "C:\x" and "\\host\share\x" on
// Windows); VolumeName also rejects drive-relative ("C:x") and UNC volumes;
// the separator prefix catches rooted-but-volumeless paths ("\x" on Windows,
// produced by a POSIX "/x" action) that filepath.Join would otherwise nest
// under the root silently.
func syncLocalTarget(localRoot, slashPath string) (string, error) {
	relPath := filepath.FromSlash(slashPath)
	if filepath.IsAbs(relPath) || filepath.VolumeName(relPath) != "" ||
		strings.HasPrefix(relPath, string(filepath.Separator)) || strings.HasPrefix(slashPath, "/") {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	target := filepath.Join(localRoot, relPath)
	rel, err := filepath.Rel(localRoot, target)
	if err != nil {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	return target, nil
}

// syncCanonicalTarget resolves slashPath against localRoot and asserts
// CANONICAL containment: symlinked components (in the target itself or any
// intermediate directory) that would take the filesystem operation outside
// the root are refused. This mirrors contents.assertSafeLocalChild and
// closes the remote→local hole where plan paths come from the remote
// listing: a pre-existing symlinked subdirectory in a cloned tree must not
// turn a download/delete into a write/delete outside the root, and an
// upload must not re-open a swapped-in symlink. Callers must invoke it
// immediately before the filesystem operation (after any MkdirAll).
func syncCanonicalTarget(localRoot, slashPath string) (string, error) {
	target, err := syncLocalTarget(localRoot, slashPath)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(localRoot)
	if err != nil {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	// Resolve the deepest existing ancestor (the target itself may not
	// exist yet for a download), then re-append the lexical remainder.
	probe := target
	for {
		if _, statErr := os.Lstat(probe); statErr == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	realProbe, err := filepath.EvalSymlinks(probe)
	if err != nil {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	remainder, err := filepath.Rel(probe, target)
	if err != nil {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	realTarget := filepath.Join(realProbe, remainder)
	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", &syncPathEscape{root: localRoot, path: slashPath}
	}
	return target, nil
}

// applySync performs the planned local and remote mutations. It is separate
// from planning so the local containment invariant (§4.18) is directly
// testable with crafted actions: a tampered manifest or state entry must not
// be able to read, write or delete outside localRoot.
func applySync(ctx context.Context, client contents.Client, localRoot, remote string,
	actions []syncAction, localFiles, remoteFiles map[string]syncFile,
	newHashes map[string]string) error {
	return applySyncWithCheckpoint(ctx, client, localRoot, remote, actions, localFiles, remoteFiles, newHashes, nil, nil)
}

// applySyncWithCheckpoint is applySync plus an optional checkpoint callback
// invoked after each successfully applied action (used by runSync to persist
// the manifest incrementally), and an optional metadata map kept in step
// with newHashes for the collectRemote pre-check.
// ensureSyncRemoteParent creates every missing ancestor directory of
// remote/<rel> (below remote itself, which the caller guarantees exists),
// top-down, mirroring contents.ensureRemoteDir semantics: an existing
// directory is success, only a genuine creation failure aborts the upload.
func ensureSyncRemoteParent(ctx context.Context, client contents.Client, remote, rel string) error {
	parent := path.Dir(path.Join(remote, rel))
	// Collect ancestors below remote, then create shallowest-first.
	var chain []string
	for p := parent; p != remote && p != "." && p != "/" && len(p) > len(remote); p = path.Dir(p) {
		chain = append(chain, p)
	}
	for i := len(chain) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := client.Mkdir(ctx, chain[i]); err != nil {
			// Already exists (the Contents server tolerates re-PUTting a
			// directory model in our fake; the live server may 405/409):
			// verify by listing — a listable directory is success.
			if _, listErr := client.List(ctx, chain[i]); listErr != nil {
				return err
			}
		}
	}
	return nil
}

func applySyncWithCheckpoint(ctx context.Context, client contents.Client, localRoot, remote string,
	actions []syncAction, localFiles, remoteFiles map[string]syncFile,
	newHashes map[string]string, newMeta map[string]syncMeta, checkpoint func() error) error {
	for _, a := range actions {
		if err := ctx.Err(); err != nil {
			return err
		}
		remotePath := path.Join(remote, a.Path)
		switch a.Kind {
		case "upload":
			// Canonical re-check at apply time: the collected file must not
			// have been swapped for a symlink out of the root since planning.
			localPath, err := syncCanonicalTarget(localRoot, a.Path)
			if err != nil {
				return err
			}
			// Ensure the remote parent directory exists (top-down):
			// the Contents server answers HTTP 500 for a file PUT whose
			// parent is missing, so a first sync of a nested path must
			// create intermediate directories first (live-e2e finding:
			// sub/b.txt failed while top-level files succeeded).
			if err := ensureSyncRemoteParent(ctx, client, remote, a.Path); err != nil {
				return err
			}
			// #nosec G122 -- localPath already passed syncCanonicalTarget's
			// containment check above.
			f, err := os.Open(localPath)
			if err != nil {
				return err
			}
			// Stream the upload (no whole-file buffering). The hash was
			// already computed while collecting; only when the caller did
			// not collect (direct applySync tests) do we hash via a tee.
			fileHash := ""
			var meta syncMeta
			if lf, ok := localFiles[a.Path]; ok && lf.Hash != "" {
				fileHash = lf.Hash
				meta = metaOf(lf)
			}
			src := io.Reader(f)
			var tee hash.Hash
			if fileHash == "" {
				tee = sha256.New()
				src = io.TeeReader(f, tee)
			}
			writeErr := client.WriteStream(ctx, remotePath, src, 0)
			closeErr := f.Close()
			if writeErr != nil {
				return writeErr
			}
			if closeErr != nil {
				return closeErr
			}
			if fileHash == "" {
				fileHash = hex.EncodeToString(tee.Sum(nil))
				if info, err := os.Stat(localPath); err == nil {
					meta = metaOf(syncFile{Size: info.Size(), Mod: info.ModTime()})
				}
			}
			newHashes[a.Path] = fileHash
			if newMeta != nil {
				newMeta[a.Path] = meta
			}
		case "download":
			localPath, err := syncLocalTarget(localRoot, a.Path)
			if err != nil {
				return err
			}
			dir := filepath.Dir(localPath)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			// Re-check AFTER MkdirAll: a pre-existing symlinked intermediate
			// directory must not redirect the temp file or the replace
			// outside the root.
			if _, err := syncCanonicalTarget(localRoot, a.Path); err != nil {
				return err
			}
			// CLI-04: the temp-file cleanup used to be a `defer` inside the
			// actions loop, so every download of a large sync piled a closure
			// onto the function's defer stack that only ran at the very end
			// (and re-ran os.Remove on a path already renamed). Scoping the
			// per-file work in a closure runs the cleanup per file.
			fileHash, written, model, err := func() (string, int64, *contents.Model, error) {
				// Stream into a temp file in the destination directory while
				// hashing, then atomically replace: readers never observe a
				// partial file and nothing is retained in memory.
				tmp, err := os.CreateTemp(dir, ".golab-sync-*")
				if err != nil {
					return "", 0, nil, err
				}
				tmpPath := tmp.Name()
				defer func() { _ = os.Remove(tmpPath) }()
				hw := &countingHashWriter{h: sha256.New()}
				model, err := client.ReadStream(ctx, remotePath, io.MultiWriter(tmp, hw))
				if closeErr := tmp.Close(); err == nil && closeErr != nil {
					err = closeErr
				}
				if err != nil {
					return "", 0, nil, err
				}
				// CreateTemp is already 0600; keep that posture explicitly.
				if err := platform.MakePrivate(tmpPath); err != nil {
					return "", 0, nil, err
				}
				if err := platform.ReplaceAtomic(tmpPath, localPath); err != nil {
					return "", 0, nil, err
				}
				return hex.EncodeToString(hw.h.Sum(nil)), hw.n, model, nil
			}()
			if err != nil {
				return err
			}
			newHashes[a.Path] = fileHash
			if newMeta != nil {
				if rf, ok := remoteFiles[a.Path]; ok {
					newMeta[a.Path] = metaOf(rf)
				} else if model != nil {
					sf := syncFile{Size: written}
					if model.Size != nil {
						sf.Size = *model.Size
					}
					if model.LastModified != nil {
						sf.Mod = *model.LastModified
					}
					newMeta[a.Path] = metaOf(sf)
				}
			}
		case "delete-remote":
			if err := client.Delete(ctx, remotePath); err != nil {
				return err
			}
			delete(newHashes, a.Path)
			delete(newMeta, a.Path)
		case "delete-local":
			localPath, err := syncCanonicalTarget(localRoot, a.Path)
			if err != nil {
				return err
			}
			if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
				return err
			}
			delete(newHashes, a.Path)
			delete(newMeta, a.Path)
		case "skip":
			// Only record a baseline when both sides agree. A one-sided skip
			// must not become a baseline that hides a future deletion.
			if l, ok := localFiles[a.Path]; ok {
				if r, ok := remoteFiles[a.Path]; ok && l.Hash == r.Hash {
					newHashes[a.Path] = l.Hash
					if newMeta != nil {
						// Pre-check metadata: local size (content is
						// identical) with the remote modification time.
						newMeta[a.Path] = metaOf(syncFile{Size: l.Size, Mod: r.Mod})
					}
				}
			}
		}
		if checkpoint != nil {
			if err := checkpoint(); err != nil {
				return err
			}
		}
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// syncNotebookDiff canonicalises notebooks through internal/nb and prints a
// compact unified diff. Outputs and execution counts are stripped by default
// so a notebook diff is reviewable in git.
func syncNotebookDiff(ctx context.Context, d *app.Deps, client contents.Client,
	local, remote string, includeOutputs bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	localBytes, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	model, err := client.Read(ctx, remote)
	if err != nil {
		return err
	}
	a, err := canonicalNotebook(localBytes, includeOutputs)
	if err != nil {
		return err
	}
	b, err := canonicalNotebook(model.Content, includeOutputs)
	if err != nil {
		return err
	}
	diff := unifiedDiff(a, b, filepath.Base(local), path.Base(remote))
	if diff != "" {
		fmt.Fprint(d.Stdout, diff)
	}
	return nil
}

var volatileNotebookMetadata = map[string]bool{
	"execution": true, "executionInfo": true, "collapsed": true,
	"scrolled": true, "colab": true, "widgets": true,
}

func canonicalNotebook(raw []byte, includeOutputs bool) (string, error) {
	n, err := nb.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("sync: invalid notebook: %w", err)
	}
	for i := range n.Cells {
		c := &n.Cells[i]
		for k := range volatileNotebookMetadata {
			delete(c.Metadata, k)
		}
		if !includeOutputs {
			c.Outputs = nil
			c.ExecutionCount = nil
		}
	}
	for k := range volatileNotebookMetadata {
		delete(n.Metadata, k)
	}
	b, err := nb.Marshal(n)
	if err != nil {
		return "", err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		return "", err
	}
	return pretty.String(), nil
}

// unifiedDiff emits one hunk with three lines of context. It is intentionally
// simple and deterministic; notebooks are small enough that a full LCS is not
// needed for the "did the code change?" question.
func unifiedDiff(a, b, labelA, labelB string) string {
	if a == b {
		return ""
	}
	al := strings.Split(strings.TrimSuffix(a, "\n"), "\n")
	bl := strings.Split(strings.TrimSuffix(b, "\n"), "\n")
	prefix := 0
	for prefix < len(al) && prefix < len(bl) && al[prefix] == bl[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(al)-prefix && suffix < len(bl)-prefix &&
		al[len(al)-1-suffix] == bl[len(bl)-1-suffix] {
		suffix++
	}
	removed, added := al[prefix:len(al)-suffix], bl[prefix:len(bl)-suffix]
	start := prefix - 3
	if start < 0 {
		start = 0
	}
	before, after := al[start:prefix], al[len(al)-suffix:]
	if len(after) > 3 {
		after = after[:3]
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n@@ -%d,%d +%d,%d @@\n",
		labelA, labelB, start+1, len(before)+len(removed)+len(after),
		start+1, len(before)+len(added)+len(after))
	for _, line := range before {
		out.WriteString(" " + line + "\n")
	}
	for _, line := range removed {
		out.WriteString("-" + line + "\n")
	}
	for _, line := range added {
		out.WriteString("+" + line + "\n")
	}
	for _, line := range after {
		out.WriteString(" " + line + "\n")
	}
	return out.String()
}
