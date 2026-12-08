package repl

// The terminal-escape sanitiser is canonicalised in internal/render
// (AUDIT-05 dedup: this package formerly carried a second, divergent copy).
// repl delegates so remote kernel text gets identical treatment on every
// surface. render does not import repl, so there is no cycle.

import (
	"io"

	"github.com/20Youssef10/golab/internal/render"
)

// sanitize removes terminal control sequences from untrusted remote output,
// preserving only SGR colour. See render.Sanitize.
func sanitize(s string) string { return render.Sanitize(s) }

// SanitizeWriter returns a writer that sanitises everything written to it and
// forwards the result to w. Scanner state is kept across Write calls, so an
// escape sequence split over several writes is handled correctly. See
// render.SanitizeWriter.
func SanitizeWriter(w io.Writer) io.Writer { return render.SanitizeWriter(w) }
