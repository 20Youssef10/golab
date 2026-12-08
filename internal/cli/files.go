package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/kballard/go-shellquote"
	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/contents"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/platform"
)

func contentsForSession(ctx context.Context, d *app.Deps, name string) (contents.Client, string, error) {
	resolved, err := resolveSessionName(ctx, d, name)
	if err != nil {
		return nil, "", sessionErr(name, err)
	}
	s, err := d.GetSession(ctx, resolved)
	if err != nil {
		return nil, "", sessionErr(resolved, err)
	}
	c, err := d.ContentsFor(s)
	if err != nil {
		return nil, "", err
	}
	return c, resolved, nil
}

func lsCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "ls [PATH]",
		Short: "List files in a session",
		Args:  maxArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			remote := "content"
			if len(args) > 0 {
				remote = args[0]
			}
			c, session, err := contentsForSession(cmd.Context(), d, name)
			if err != nil {
				return err
			}
			model, err := c.List(cmd.Context(), remote)
			if err != nil {
				return exitf(1, "[colab] Error: %s", logx.Redact(err.Error()))
			}
			if model.Type != "directory" {
				fmt.Fprintln(d.Stdout, model.Name)
				return nil
			}
			entries := append([]contents.Model(nil), model.Entries...)
			sort.SliceStable(entries, func(i, j int) bool {
				di := entries[i].Type == "directory"
				dj := entries[j].Type == "directory"
				if di != dj {
					return di
				}
				return entries[i].Name < entries[j].Name
			})
			for _, e := range entries {
				suffix := ""
				if e.Type == "directory" {
					suffix = "/"
				}
				fmt.Fprintln(d.Stdout, e.Name+suffix)
			}
			writeEvent(d, session, "file_operation", map[string]any{"op": "ls", "path": remote})
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	return cmd
}

func rmCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "rm PATH",
		Short: "Remove a remote file",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			c, session, err := contentsForSession(cmd.Context(), d, name)
			if err != nil {
				return err
			}
			if err := c.Delete(cmd.Context(), args[0]); err != nil {
				return exitf(1, "[colab] Error: %s", logx.Redact(err.Error()))
			}
			writeEvent(d, session, "file_operation", map[string]any{"op": "rm", "path": args[0]})
			fmt.Fprintf(d.Stderr, "[colab] Deleted %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	return cmd
}

func uploadCommand() *cobra.Command {
	var name string
	var recursive bool
	var jobs int
	cmd := &cobra.Command{
		Use:   "upload LOCAL REMOTE",
		Short: "Upload a file or directory to a session",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			local, remote := args[0], args[1]
			info, err := os.Stat(local)
			if err != nil {
				label := "file"
				if recursive {
					label = "path"
				}
				return exitf(1, "[colab] Local %s '%s' not found.", label, local)
			}
			if info.IsDir() && !recursive {
				return exitf(1, "[colab] '%s' is a directory. Use -r/--recursive to upload directories.", local)
			}
			if jobs < 1 || jobs > 32 {
				return usagef("[colab] upload: --jobs must be between 1 and 32")
			}
			c, session, err := contentsForSession(cmd.Context(), d, name)
			if err != nil {
				return err
			}
			if info.IsDir() {
				count, err := c.UploadDirJobs(cmd.Context(), local, remote, jobs)
				if err != nil {
					return exitf(1, "[colab] Upload failed: %s", logx.Redact(err.Error()))
				}
				writeEvent(d, session, "file_operation", map[string]any{
					"op": "upload", "local": local, "remote": remote,
					"recursive": true, "count": count, "jobs": jobs,
				})
				fmt.Fprintf(d.Stderr, "[colab] Uploaded directory '%s' (%d file(s)) to '%s'\n", local, count, remote)
				return nil
			}
			f, err := os.Open(local)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			if err := c.WriteStream(cmd.Context(), remote, f, contents.DefaultChunkSize); err != nil {
				return exitf(1, "[colab] Upload failed: %s", logx.Redact(err.Error()))
			}
			writeEvent(d, session, "file_operation", map[string]any{
				"op": "upload", "local": local, "remote": remote,
			})
			fmt.Fprintf(d.Stderr, "[colab] Uploaded '%s' to '%s'\n", local, remote)
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "Recursively upload a directory")
	cmd.Flags().IntVarP(&jobs, "jobs", "j", 4, "Parallel file uploads for -r (1-32; use 1 for sequential uploads)")
	return cmd
}

func downloadCommand() *cobra.Command {
	var name string
	var recursive bool
	cmd := &cobra.Command{
		Use:   "download REMOTE LOCAL",
		Short: "Download a file or directory from a session",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			remote, local := args[0], args[1]
			c, session, err := contentsForSession(cmd.Context(), d, name)
			if err != nil {
				return err
			}
			if recursive {
				count, err := c.DownloadDir(cmd.Context(), remote, local)
				if err != nil {
					return exitf(1, "[colab] Download failed: %s", logx.Redact(err.Error()))
				}
				writeEvent(d, session, "file_operation", map[string]any{
					"op": "download", "remote": remote, "local": local,
					"recursive": true, "count": count,
				})
				fmt.Fprintf(d.Stderr, "[colab] Downloaded directory '%s' (%d file(s)) to '%s'\n", remote, count, local)
				return nil
			}
			// Resolve the destination before touching the filesystem: a
			// LOCAL that is an existing directory (or ends with a separator)
			// means "put the file inside it under its remote base name",
			// mirroring contents.DownloadDir's directory-target rules.
			// Without this the atomic replace below fails with EISDIR.
			dest := local
			endsWithSep := strings.HasSuffix(local, "/") || strings.HasSuffix(local, string(filepath.Separator))
			if endsWithSep {
				if base := path.Base(remote); base != "." && base != "/" && base != "" {
					dest = filepath.Join(local, base)
				}
			} else if info, err := os.Stat(local); err == nil && info.IsDir() {
				if base := path.Base(remote); base != "." && base != "/" && base != "" {
					dest = filepath.Join(local, base)
				}
			}
			dir := filepath.Dir(dest)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			tmp, err := os.CreateTemp(dir, ".golab-download-*")
			if err != nil {
				return err
			}
			tmpPath := tmp.Name()
			defer func() { _ = os.Remove(tmpPath) }()
			_, err = c.ReadStream(cmd.Context(), remote, tmp)
			if closeErr := tmp.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
			if err != nil {
				if errors.Is(err, contents.ErrIsDirectory) {
					return exitf(1, "[colab] Download failed: %s. Use -r/--recursive to download directories.", logx.Redact(err.Error()))
				}
				return exitf(1, "[colab] Download failed: %s", logx.Redact(err.Error()))
			}
			// Owner-only mode (0600 via MakePrivate) is deliberate: downloads
			// may hold credentials/datasets from the VM, and this matches
			// the recursive download path (contents downloadSingleFromTemp
			// chmods 0600). It is not a general-purpose "files should be
			// private" stance — just the existing security posture for
			// data-plane transfers, preserved here.
			if err := platform.MakePrivate(tmpPath); err != nil {
				return err
			}
			// Shared atomic replace (SEC-07): on Windows this is a
			// MoveFileEx(REPLACE_EXISTING) — the destination is never
			// pre-deleted, so a crash cannot leave it missing.
			if err := platform.ReplaceAtomic(tmpPath, dest); err != nil {
				return err
			}
			writeEvent(d, session, "file_operation", map[string]any{
				"op": "download", "remote": remote, "local": dest,
			})
			fmt.Fprintf(d.Stderr, "[colab] Downloaded '%s' to '%s'\n", remote, dest)
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "Recursively download a directory")
	return cmd
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func editorCommand() string {
	if v := strings.TrimSpace(os.Getenv("VISUAL")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("EDITOR")); v != "" {
		return v
	}
	switch runtime.GOOS {
	case "windows":
		return "notepad"
	default:
		if platform.IsTermux() {
			return "nano"
		}
		return "vi"
	}
}

func editCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "edit REMOTE",
		Short: "Edit a file on a running Colab session",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			remote := args[0]
			c, session, err := contentsForSession(cmd.Context(), d, name)
			if err != nil {
				return err
			}
			dir, err := os.MkdirTemp(platform.TempDir(), "colab-edit-")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(dir) }()
			local := filepath.Join(dir, "file"+filepath.Ext(remote))
			f, err := os.OpenFile(local, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, err = c.ReadStream(cmd.Context(), remote, f)
			if closeErr := f.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
			if err != nil && !errors.Is(err, contents.ErrNotFound) {
				// Δ12: unlike upstream, a non-404 error must never lead to an
				// empty buffer being uploaded over the real remote file.
				return exitf(1, "[colab] Download failed: %s", logx.Redact(err.Error()))
			}
			before, err := fileSHA256(local)
			if err != nil {
				return err
			}
			parts, err := shellquote.Split(editorCommand())
			if err != nil || len(parts) == 0 {
				return usagef("[colab] Invalid editor command: %s", editorCommand())
			}
			parts = append(parts, local)
			editor := exec.CommandContext(cmd.Context(), parts[0], parts[1:]...)
			editor.Stdin, editor.Stdout, editor.Stderr = d.Stdin, d.Stdout, d.Stderr
			if err := editor.Run(); err != nil {
				return exitf(1, "[colab] Editor failed: %s", logx.Redact(err.Error()))
			}
			after, err := fileSHA256(local)
			if err != nil {
				return err
			}
			if after == before {
				fmt.Fprintf(d.Stderr, "[colab] No changes made to '%s'\n", remote)
				return nil
			}
			src, err := os.Open(local)
			if err != nil {
				return err
			}
			defer func() { _ = src.Close() }()
			if err := c.WriteStream(cmd.Context(), remote, src, contents.DefaultChunkSize); err != nil {
				return exitf(1, "[colab] Upload failed: %s", logx.Redact(err.Error()))
			}
			writeEvent(d, session, "file_operation", map[string]any{"op": "edit", "remote": remote})
			fmt.Fprintf(d.Stderr, "[colab] Edited and uploaded '%s'\n", remote)
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	return cmd
}

func registerFileCommands(root *cobra.Command) {
	root.AddCommand(lsCommand())
	root.AddCommand(rmCommand())
	root.AddCommand(uploadCommand())
	root.AddCommand(downloadCommand())
	root.AddCommand(editCommand())
}
