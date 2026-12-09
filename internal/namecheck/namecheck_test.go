package namecheck

import (
	"strings"
	"testing"
)

// Mirrors internal/state's TestValidateName (upstream
// tests/test_state.py::test_invalid_names, D-2) so the leaf package pins
// exactly the semantics state.ValidateName delegates to, plus the reserved
// metadata key and further Windows device names the verbatim rule rejects.
func TestValidateName(t *testing.T) {
	for _, name := range []string{"s1", "a.b_c-d", strings.Repeat("x", 64)} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q should be valid: %v", name, err)
		}
	}
	for _, name := range []string{"", ".hidden", "../x", "a/b", "CON", strings.Repeat("x", 65)} {
		if err := ValidateName(name); err == nil {
			t.Errorf("%q should be invalid", name)
		}
	}
	// Verbatim-rule edges: the reserved metadata key, case-insensitive
	// Windows device names (including before a dot), and a minimal valid
	// one-character name.
	for _, name := range []string{"schema_version", "con", "con.txt", "COM1", "lpt9.x", "aux"} {
		if err := ValidateName(name); err == nil {
			t.Errorf("%q should be invalid", name)
		}
	}
	for _, name := range []string{"a", "A0._-x", "console"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q should be valid: %v", name, err)
		}
	}
}
