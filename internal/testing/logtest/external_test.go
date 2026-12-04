package logtest_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// TestCaptureFromExternalTestPackage is not parallel, as it captures the process-wide logger. Its frames are named after
// package logtest_test while its file sits in the logtest directory, as an external test package's do
func TestCaptureFromExternalTestPackage(t *testing.T) {
	logged := logtest.Capture(t)
	log.Infoln(log.Global, "external")
	assert.Equal(t, []logtest.Line{{Header: "[INFO]", SubLogger: "LOG", Message: "external"}}, logged(), "Capture should keep the line of a caller in an external test package")
}
