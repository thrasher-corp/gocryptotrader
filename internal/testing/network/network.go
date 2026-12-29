// Package network reserves local addresses for the servers tests start, and checks whether those servers accept
// connections
package network

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PortRange is a run of ports that one package's tests reserve addresses from; go test runs packages in separate
// processes at the same time, and a reservation holds only within its own process, so each package takes a range of its
// own. Each package's range lies below the ephemeral range, which starts at 32768 on Linux and 49152 on macOS and
// Windows by default, so unless a host lowers it, the system never hands a reserved port to a listener on port 0 or to
// an outgoing connection before the test's server binds it
type PortRange struct {
	First int
	Count int
}

// valid reports whether the range holds at least one port and every port lies within ports 1 to 65535
func (p PortRange) valid() bool {
	return p.First >= 1 && p.Count >= 1 && p.First <= 65535-(p.Count-1)
}

// The tests of the engine, gctrpc/grpcserver and backtester/engine packages reserve addresses from these ranges
var (
	EnginePorts           = PortRange{First: 10000, Count: 10000}
	GRPCServerPorts       = PortRange{First: 20000, Count: 10000}
	BacktesterEnginePorts = PortRange{First: 30000, Count: 2000}
)

// reservedPorts holds the ports ReserveAddress has handed to tests that are still running
var reservedPorts sync.Map

var (
	errNoFreePort       = errors.New("no free port")
	errInvalidPortRange = errors.New("invalid port range")
)

// ReserveAddress returns an address on host with a free port from ports, held for the test until it ends
func ReserveAddress(t *testing.T, host string, ports PortRange) string {
	t.Helper()
	address, err := reserveFreeAddress(t, host, ports)
	require.NoError(t, err, "ReserveAddress must find a free port")
	return address
}

// reserveFreeAddress draws up to 100 ports from ports and returns an address on host with the first that no running
// test holds and that host can listen on, held for the test until it ends. It refuses a range that holds no port or
// reaches outside ports 1 to 65535, and if every draw fails, its error wraps the last error from listening, if any
func reserveFreeAddress(t *testing.T, host string, ports PortRange) (string, error) {
	t.Helper()
	if !ports.valid() {
		return "", fmt.Errorf("%w: %d ports from %d", errInvalidPortRange, ports.Count, ports.First)
	}
	listenConfig := net.ListenConfig{}
	var listenErr error
	for range 100 {
		port := ports.First + rand.IntN(ports.Count) //nolint:gosec // a test port needs no cryptographic randomness
		if _, taken := reservedPorts.LoadOrStore(port, struct{}{}); taken {
			continue
		}
		address := net.JoinHostPort(host, strconv.Itoa(port))
		lis, err := listenConfig.Listen(t.Context(), "tcp", address)
		if err != nil {
			reservedPorts.Delete(port)
			listenErr = err
			continue
		}
		require.NoError(t, lis.Close(), "Close must not error")
		t.Cleanup(func() { reservedPorts.Delete(port) })
		return address, nil
	}
	err := fmt.Errorf("%w on %s in 100 draws from ports %d to %d", errNoFreePort, host, ports.First, ports.First+ports.Count-1)
	if listenErr != nil {
		return "", fmt.Errorf("%w: %w", err, listenErr)
	}
	return "", err
}

// CanDial reports whether address accepts a TCP connection within 100 milliseconds
func CanDial(t *testing.T, address string) bool {
	t.Helper()
	dialer := net.Dialer{Timeout: 100 * time.Millisecond}
	conn, err := dialer.DialContext(t.Context(), "tcp", address)
	if err != nil {
		return false
	}
	assert.NoError(t, conn.Close(), "Close should not error")
	return true
}
