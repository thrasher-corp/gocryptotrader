//go:build !unix

package grpcclient

import "testing"

// makeFIFO skips the test, as creating a FIFO needs a Unix system
func makeFIFO(t *testing.T, _ string) {
	t.Helper()
	t.Skip("creating a FIFO needs a Unix system")
}
