package colabapi_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/testutil/fakecolab"
)

// B8: cancelling during a slow Public API assign wait sends the LRO
// :cancel RPC (background context) and returns a typed error wrapping the
// context error, instead of abandoning the provisioning VM silently.
func TestPublicAssignCancelSendsOperationCancel(t *testing.T) {
	fake := fakecolab.New()
	defer fake.Close()
	fake.SetPublicAssign(fakecolab.PublicOperationSpec{
		Polls: 50,
		Runtime: fakecolab.Runtime{
			Name: "runtimes/r-slow", Endpoint: "m-s-slow", Token: "tok",
		},
	})
	// First :wait hangs until the client disconnects.
	fake.SetFault(fakecolab.Fault{Method: http.MethodGet, PathContains: ":wait", Hang: true, Times: 1})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := publicClient(t, fake).Assign(ctx, colabapi.AssignRequest{NotebookHash: fixedHash(t)})
		done <- err
	}()
	// Wait until the :wait request is in flight, then cancel (Ctrl+C).
	deadline := time.Now().Add(5 * time.Second)
	for {
		found := false
		for _, r := range fake.Requests() {
			if r.Method == http.MethodGet && len(r.Path) >= 5 && r.Path[len(r.Path)-5:] == ":wait" {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never saw :wait request")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		require.Error(t, err)
		require.True(t, errors.Is(err, colabapi.ErrOperationCancelled), "got %v", err)
		require.True(t, errors.Is(err, context.Canceled), "got %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Assign did not return after cancel")
	}
	require.Equal(t, []string{"operations/op-1"}, fake.PublicCancels())
}
