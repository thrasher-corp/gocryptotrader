//go:build unix

package grpcclient

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// makeFIFO creates a FIFO at path. When the test ends it opens the FIFO for writing, releasing any reader still waiting
// for a writer
func makeFIFO(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, syscall.Mkfifo(path, 0o600), "Mkfifo must not error")
	t.Cleanup(func() {
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
}
