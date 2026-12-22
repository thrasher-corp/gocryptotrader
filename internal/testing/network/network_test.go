package network

import (
	"io"
	"math"
	"math/rand/v2"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testPorts is this package's own range, apart from the packages whose tests can run in other processes at the same time
var testPorts = PortRange{First: 32000, Count: 768}

// Serial, so each release can be checked once its subtest has ended
func TestReserveAddress(t *testing.T) {
	_, heldPortText, err := net.SplitHostPort(ReserveAddress(t, "127.0.0.1", testPorts))
	require.NoError(t, err, "SplitHostPort must not error")
	heldPort, err := strconv.Atoi(heldPortText)
	require.NoError(t, err, "Atoi must not error")
	for _, host := range []string{"localhost", "127.0.0.1"} {
		var port int
		t.Run(host, func(t *testing.T) {
			address := ReserveAddress(t, host, testPorts)
			addressHost, portText, err := net.SplitHostPort(address)
			require.NoError(t, err, "SplitHostPort must not error")
			assert.Equal(t, host, addressHost, "ReserveAddress should keep the host")
			port, err = strconv.Atoi(portText)
			require.NoError(t, err, "Atoi must not error")
			assert.GreaterOrEqual(t, port, testPorts.First, "ReserveAddress should pick a port from the first of the range")
			assert.Less(t, port, testPorts.First+testPorts.Count, "ReserveAddress should pick a port within the range")
			_, held := reservedPorts.Load(port)
			assert.True(t, held, "ReserveAddress should hold the port while its test runs")
			listenConfig := net.ListenConfig{}
			lis, err := listenConfig.Listen(t.Context(), "tcp", address)
			require.NoError(t, err, "the reserved port must be free to listen on")
			assert.NoError(t, lis.Close(), "Close should not error")
		})
		_, held := reservedPorts.Load(port)
		assert.False(t, held, "ReserveAddress should release the port once its test has ended")
		_, held = reservedPorts.Load(heldPort)
		assert.True(t, held, "ReserveAddress should keep holding a port for a test that is still running")
	}

	t.Run("ranges of one port", func(t *testing.T) {
		// Ports reserved and then released are free, so a range of one of them alone must yield it; a draw past a range's
		// end shows up for one of several such ranges
		free := make([]int, 16)
		for i := range free {
			_, portText, err := net.SplitHostPort(ReserveAddress(t, "127.0.0.1", testPorts))
			require.NoError(t, err, "SplitHostPort must not error")
			free[i], err = strconv.Atoi(portText)
			require.NoError(t, err, "Atoi must not error")
		}
		distinct := make(map[int]struct{}, len(free))
		for _, port := range free {
			distinct[port] = struct{}{}
			reservedPorts.Delete(port)
		}
		require.Len(t, distinct, len(free), "each reservation must hold a port of its own")
		for _, port := range free {
			address := ReserveAddress(t, "127.0.0.1", PortRange{First: port, Count: 1})
			assert.Equal(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), address, "ReserveAddress should return the range's only port")
		}
	})

	for _, tc := range []struct {
		name  string
		block func(t *testing.T, lower net.Listener, port int)
	}{
		{name: "busy port beside a free one", block: func(t *testing.T, lower net.Listener, _ int) {
			t.Helper()
			t.Cleanup(func() { assert.NoError(t, lower.Close(), "Close should not error") })
		}},
		{name: "held port beside a free one", block: func(t *testing.T, lower net.Listener, port int) {
			t.Helper()
			require.NoError(t, lower.Close(), "Close must not error")
			ReserveAddress(t, "127.0.0.1", PortRange{First: port, Count: 1})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each reservation must reach the free port whichever of the two it draws first, so one that gave up at the
			// blocked port would miss it about half the time. The search starts at a random port, so that test processes
			// running at the same time rarely pick the same pair
			listenConfig := net.ListenConfig{}
			listen := func(port int) net.Listener {
				if _, held := reservedPorts.Load(port); held {
					return nil
				}
				lis, err := listenConfig.Listen(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
				if err != nil {
					return nil
				}
				return lis
			}
			pairs := testPorts.Count - 1
			start := rand.IntN(pairs) //nolint:gosec // a test port needs no cryptographic randomness
			var lower net.Listener
			blockedPort := 0
			for i := range pairs {
				port := testPorts.First + (start+i)%pairs
				lis := listen(port)
				if lis == nil {
					continue
				}
				upper := listen(port + 1)
				if upper == nil {
					require.NoError(t, lis.Close(), "Close must not error")
					continue
				}
				require.NoError(t, upper.Close(), "Close must not error")
				lower, blockedPort = lis, port
				break
			}
			require.NotNil(t, lower, "two neighbouring free ports must be found")
			tc.block(t, lower, blockedPort)
			for i := range 20 {
				t.Run("reservation "+strconv.Itoa(i+1), func(t *testing.T) {
					address := ReserveAddress(t, "127.0.0.1", PortRange{First: blockedPort, Count: 2})
					assert.Equal(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(blockedPort+1)), address, "ReserveAddress should skip the blocked port for the free one")
				})
			}
		})
	}

	t.Run("each package keeps its range", func(t *testing.T) {
		assert.Equal(t, PortRange{First: 10000, Count: 10000}, EnginePorts, "EnginePorts should keep the engine tests' range")
		assert.Equal(t, PortRange{First: 20000, Count: 10000}, GRPCServerPorts, "GRPCServerPorts should keep the gRPC server tests' range")
		assert.Equal(t, PortRange{First: 30000, Count: 2000}, BacktesterEnginePorts, "BacktesterEnginePorts should keep the backtester engine tests' range")
	})

	t.Run("ranges lie apart between the privileged and ephemeral ports", func(t *testing.T) {
		ranges := []PortRange{EnginePorts, GRPCServerPorts, BacktesterEnginePorts, testPorts}
		for i, r := range ranges {
			assert.GreaterOrEqual(t, r.First, 1024, "a port range should start above the privileged ports")
			assert.Positive(t, r.Count, "a port range should hold a port")
			assert.LessOrEqual(t, r.First+r.Count, 32768, "a port range should end below the ephemeral range")
			for _, other := range ranges[i+1:] {
				assert.Falsef(t, r.First < other.First+other.Count && other.First < r.First+r.Count, "port ranges %v and %v should not overlap", r, other)
			}
		}
	})
}

func TestReserveFreeAddress(t *testing.T) {
	t.Parallel()

	t.Run("port held for a running test", func(t *testing.T) {
		t.Parallel()
		_, portText, err := net.SplitHostPort(ReserveAddress(t, "127.0.0.1", testPorts))
		require.NoError(t, err, "SplitHostPort must not error")
		port, err := strconv.Atoi(portText)
		require.NoError(t, err, "Atoi must not error")
		_, err = reserveFreeAddress(t, "127.0.0.1", PortRange{First: port, Count: 1})
		assert.ErrorIs(t, err, errNoFreePort, "reserveFreeAddress should not hand out a port held for a running test")
		assert.EqualError(t, err, "no free port on 127.0.0.1 in 100 draws from ports "+portText+" to "+portText, "reserveFreeAddress should wrap no listen error when every draw finds the port held")
		_, held := reservedPorts.Load(port)
		assert.True(t, held, "reserveFreeAddress should leave a running test's hold in place")
	})

	t.Run("port another listener holds", func(t *testing.T) {
		t.Parallel()
		_, heldPortText, err := net.SplitHostPort(ReserveAddress(t, "127.0.0.1", testPorts))
		require.NoError(t, err, "SplitHostPort must not error")
		heldPort, err := strconv.Atoi(heldPortText)
		require.NoError(t, err, "Atoi must not error")
		listenConfig := net.ListenConfig{}
		lis, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err, "Listen must not error")
		t.Cleanup(func() { assert.NoError(t, lis.Close(), "Close should not error") })
		_, portText, err := net.SplitHostPort(lis.Addr().String())
		require.NoError(t, err, "SplitHostPort must not error")
		port, err := strconv.Atoi(portText)
		require.NoError(t, err, "Atoi must not error")
		_, err = reserveFreeAddress(t, "127.0.0.1", PortRange{First: port, Count: 1})
		assert.ErrorIs(t, err, errNoFreePort, "reserveFreeAddress should not hand out a port another listener holds")
		var listenErr *net.OpError
		assert.ErrorAs(t, err, &listenErr, "reserveFreeAddress should wrap the error from listening on a busy port")
		assert.ErrorContains(t, err, "no free port on 127.0.0.1 in 100 draws from ports "+portText+" to "+portText+": listen tcp 127.0.0.1:"+portText, "reserveFreeAddress should name the host, the draws and the range before the error from listening on the busy port")
		_, held := reservedPorts.Load(port)
		assert.False(t, held, "reserveFreeAddress should release a port it could not listen on")
		_, held = reservedPorts.Load(heldPort)
		assert.True(t, held, "reserveFreeAddress should keep holding the ports of running tests")
	})

	t.Run("host it cannot listen on", func(t *testing.T) {
		t.Parallel()
		_, err := reserveFreeAddress(t, "127.0.0.1\x00", testPorts)
		assert.ErrorIs(t, err, errNoFreePort, "reserveFreeAddress should not hand out an address on a host it cannot listen on")
		var listenErr *net.OpError
		assert.ErrorAs(t, err, &listenErr, "reserveFreeAddress should wrap the error from listening on the host")
		assert.ErrorContains(t, err, "no free port on 127.0.0.1\x00 in 100 draws from ports "+strconv.Itoa(testPorts.First)+" to "+strconv.Itoa(testPorts.First+testPorts.Count-1)+": listen tcp", "reserveFreeAddress should name the host, the draws and the range before the error from listening on the host")
	})

	for _, tc := range []struct {
		name  string
		ports PortRange
	}{
		{name: "range starting at port zero", ports: PortRange{First: 0, Count: 1}},
		{name: "range of no ports", ports: PortRange{First: 1, Count: 0}},
		{name: "range beyond the last port", ports: PortRange{First: 65535, Count: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := reserveFreeAddress(t, "127.0.0.1", tc.ports)
			assert.ErrorIs(t, err, errInvalidPortRange, "reserveFreeAddress should refuse a range that holds no port or reaches outside the TCP ports")
		})
	}
}

func TestPortRangeValid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ports PortRange
		valid bool
	}{
		{name: "first port", ports: PortRange{First: 1, Count: 1}, valid: true},
		{name: "last port", ports: PortRange{First: 65535, Count: 1}, valid: true},
		{name: "every port", ports: PortRange{First: 1, Count: 65535}, valid: true},
		{name: "port zero", ports: PortRange{First: 0, Count: 1}},
		{name: "negative first port", ports: PortRange{First: -1, Count: 2}},
		{name: "no ports", ports: PortRange{First: 1, Count: 0}},
		{name: "negative count", ports: PortRange{First: 1, Count: -1}},
		{name: "beyond the last port", ports: PortRange{First: 65535, Count: 2}},
		{name: "first port beyond the last", ports: PortRange{First: 65536, Count: 1}},
		{name: "largest count", ports: PortRange{First: 2, Count: math.MaxInt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.valid, tc.ports.valid(), "valid should report whether the range holds at least one port and every port lies within 1 to 65535")
		})
	}
}

func TestCanDial(t *testing.T) {
	t.Parallel()
	address := ReserveAddress(t, "127.0.0.1", testPorts)
	listenConfig := net.ListenConfig{}
	lis, err := listenConfig.Listen(t.Context(), "tcp", address)
	require.NoError(t, err, "Listen must not error")
	assert.True(t, CanDial(t, address), "CanDial should connect to a listening address")
	require.NoError(t, lis.Close(), "Close must not error")
	assert.False(t, CanDial(t, address), "CanDial should not connect once the listener has closed")

	listen := func(t *testing.T, address string) net.Listener {
		t.Helper()
		lis, err := listenConfig.Listen(t.Context(), "tcp", address)
		require.NoError(t, err, "Listen must not error")
		t.Cleanup(func() { assert.NoError(t, lis.Close(), "Close should not error") })
		return lis
	}

	t.Run("host name", func(t *testing.T) {
		t.Parallel()
		_, port, err := net.SplitHostPort(listen(t, "127.0.0.1:0").Addr().String())
		require.NoError(t, err, "SplitHostPort must not error")
		assert.True(t, CanDial(t, net.JoinHostPort("localhost", port)), "CanDial should resolve a host name")
	})

	t.Run("IPv6 loopback", func(t *testing.T) {
		t.Parallel()
		lis, err := listenConfig.Listen(t.Context(), "tcp", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback is unavailable: %v", err)
		}
		t.Cleanup(func() { assert.NoError(t, lis.Close(), "Close should not error") })
		assert.True(t, CanDial(t, lis.Addr().String()), "CanDial should connect to an IPv6 address")
	})

	t.Run("connection closed", func(t *testing.T) {
		t.Parallel()
		lis := listen(t, "127.0.0.1:0")
		accepted := make(chan net.Conn, 1)
		go func() {
			if conn, err := lis.Accept(); err == nil {
				accepted <- conn
			}
		}()
		require.True(t, CanDial(t, lis.Addr().String()), "CanDial must connect to a listening address")
		var conn net.Conn
		select {
		case conn = <-accepted:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the listener must accept CanDial's connection")
		}
		t.Cleanup(func() { assert.NoError(t, conn.Close(), "Close should not error") })
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)), "SetReadDeadline must not error")
		_, err := conn.Read(make([]byte, 1))
		assert.ErrorIs(t, err, io.EOF, "CanDial should close its connection")
	})

	t.Run("test context done", func(t *testing.T) {
		t.Parallel()
		address := listen(t, "127.0.0.1:0").Addr().String()
		t.Cleanup(func() {
			assert.False(t, CanDial(t, address), "CanDial should not connect once the test's context is done")
		})
	})
}
