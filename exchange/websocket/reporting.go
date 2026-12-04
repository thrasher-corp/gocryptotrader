package websocket

import (
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/log"
)

// ProcessReporterManager defines an interface for managing ProcessReporter instances across connections, this will
// create a new ProcessReporter instance for each new connection reader as they spawn.
type ProcessReporterManager interface {
	New(conn Connection) ProcessReporter
}

// ProcessReporter defines an interface for reporting processed data from a connection
type ProcessReporter interface {
	// Report logs the processing time for a received data packet and updates metrics.
	// read is the time the data was read from the connection.
	// data is the raw data received from the connection.
	// err is any error that occurred while processing the data.
	Report(read time.Time, data []byte, err error)
	// Close closes the process reporter and handles any cleanup.
	Close()
}

// SetProcessReportManager sets the reporter factory for future connection readers
func (m *Manager) SetProcessReportManager(rm ProcessReporterManager) {
	m.processReporterMu.Lock()
	defer m.processReporterMu.Unlock()
	m.processReporter = rm
}

// NewDefaultProcessReporterManager returns a new defaultProcessReporterManager instance
func NewDefaultProcessReporterManager() ProcessReporterManager {
	return &defaultProcessReporterManager{period: time.Minute}
}

// defaultProcessReporterManager is a default implementation of ProcessReporter
type defaultProcessReporterManager struct {
	period time.Duration
	nextID atomic.Int64
}

// New returns a new DefaultProcessReporter instance for a connection
func (d *defaultProcessReporterManager) New(conn Connection) ProcessReporter {
	reporter := &defaultProcessReporter{
		ch:           make(chan struct{}),
		connectionID: d.nextID.Add(1),
	}
	var host string
	if endpoint, err := url.Parse(conn.GetURL()); err == nil {
		host = endpoint.Host
	}
	go reporter.collectMetrics(host, d.period)
	return reporter
}

// DefaultProcessReporter provides a thread-safe implementation of the ProcessReporter interface.
// It tracks operation metrics, including the number of operations, average processing time, and peak processing time.
type defaultProcessReporter struct {
	operations          int64
	errors              int64
	totalProcessingTime time.Duration
	peakProcessingTime  time.Duration
	connectionID        int64
	ch                  chan struct{}
	m                   sync.Mutex
}

// Report logs the processing time for a received data packet and updates metrics.
func (r *defaultProcessReporter) Report(read time.Time, _ []byte, err error) {
	processingDuration := time.Since(read)
	r.m.Lock()
	defer r.m.Unlock()
	r.operations++
	if err != nil {
		r.errors++
	}
	r.totalProcessingTime += processingDuration
	if processingDuration > r.peakProcessingTime {
		r.peakProcessingTime = processingDuration
	}
}

// Close closes the process reporter
func (r *defaultProcessReporter) Close() {
	r.m.Lock()
	close(r.ch)
	r.m.Unlock()
}

// collectMetrics runs in a separate goroutine to periodically log aggregated metrics.
func (r *defaultProcessReporter) collectMetrics(host string, period time.Duration) {
	windowStart := time.Now()
	timer := time.NewTimer(time.Until(time.Now().Truncate(period).Add(period)))
	defer timer.Stop()

	for {
		select {
		case <-r.ch:
			return
		case <-timer.C:
			r.m.Lock()
			windowEnd := time.Now()
			if r.operations > 0 {
				avgOperationsPerSecond := operationsPerSecond(r.operations, windowStart, windowEnd)
				avgProcessingTime := r.totalProcessingTime / time.Duration(r.operations)
				peakTime := r.peakProcessingTime
				errors := r.errors
				// Reset metrics for the next interval.
				r.operations, r.totalProcessingTime, r.peakProcessingTime, r.errors = 0, 0, 0, 0
				r.m.Unlock()
				// Log metrics outside of the critical section to avoid blocking other threads.
				log.Debugf(log.WebsocketMgr, "Connection: %s #%d Operations/Second: %.2f, Avg Processing/Operation: %v, Errors: %v Peak: %v", host, r.connectionID, avgOperationsPerSecond, avgProcessingTime, errors, peakTime)
			} else {
				r.m.Unlock()
			}
			windowStart = windowEnd
			timer.Reset(time.Until(time.Now().Truncate(period).Add(period)))
		}
	}
}

func operationsPerSecond(operations int64, windowStart, windowEnd time.Time) float64 {
	elapsed := windowEnd.Sub(windowStart).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float64(operations) / elapsed
}
