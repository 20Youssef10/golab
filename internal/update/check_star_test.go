package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A3: checksums.txt lines may carry the GNU coreutils binary marker
// ("<hex> *<name>"); fetchChecksum must strip the leading '*' like
// verify_local.go does, or such lines fail hex decoding.
func TestFetchChecksumStripsBinaryMarker(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sum + " *golab_1.0.0_linux_amd64.tar.gz\n"))
	}))
	defer srv.Close()
	got, err := fetchChecksum(context.Background(), Config{HTTPClient: srv.Client()}, srv.URL, "golab_1.0.0_linux_amd64.tar.gz")
	if err != nil {
		t.Fatalf("fetchChecksum: %v", err)
	}
	if got != sum {
		t.Fatalf("checksum = %q, want %q", got, sum)
	}
}
