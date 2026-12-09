// Package namecheck validates session names. It is a leaf package (standard
// library only) so name validation can be shared by packages that must not
// depend on the session store: internal/state delegates to it, and the
// history logger imports it directly instead of internal/state (B-13).
package namecheck

import (
	"fmt"
	"regexp"
	"strings"
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// schemaVersionKey mirrors the reserved top-level metadata key in
// internal/state's sessions file (state.schemaVersionKey). A session cannot
// use that name or it would shadow the metadata entry when the store is
// written. Keep the two literals in step.
const schemaVersionKey = "schema_version"

// ValidateName enforces docs/03 §6 (fixes the path-traversal defect D-2).
// This is the verbatim rule formerly implemented by internal/state; that
// package's ValidateName now delegates here so both keep identical
// semantics.
func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid session name %q: expected ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$", name)
	}
	// Reserve the top-level metadata key so a session cannot shadow
	// schema_version when the store is written.
	if name == schemaVersionKey {
		return fmt.Errorf("invalid session name %q: reserved for state metadata", name)
	}
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if windowsReserved[base] {
		return fmt.Errorf("invalid session name %q: Windows reserved device name", name)
	}
	return nil
}
