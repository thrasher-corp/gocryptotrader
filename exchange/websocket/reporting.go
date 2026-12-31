package websocket

import (
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/log"
)

// ProcessReporterManager chooses the reporter for each connection reader as it starts.
type ProcessReporterManager interface {
	// New returns the reporter for a connection reader, or nil to leave the connection unreported.
	New(conn Connection) ProcessReporter
}

// ProcessReporter defines an interface for reporting processed data from a connection
type ProcessReporter interface {
	// Report records processing time from read and any error returned by the handler.
	Report(read time.Time, err error)
	// Close closes the process reporter and handles any cleanup.
	Close()
}

// SetProcessReporterManager sets the reporter factory for future connection readers
func (m *Manager) SetProcessReporterManager(rm ProcessReporterManager) {
	m.processReporterManagerMu.Lock()
	defer m.processReporterManagerMu.Unlock()
	m.processReporterManager = rm
}

// NewDefaultProcessReporterManager returns a new defaultProcessReporterManager instance
func NewDefaultProcessReporterManager() ProcessReporterManager {
	return &defaultProcessReporterManager{period: time.Minute}
}

// defaultProcessReporterManager creates reporters that aggregate and log metrics.
type defaultProcessReporterManager struct {
	period time.Duration
	nextID atomic.Int64
}

// New starts collecting processing metrics for the connection.
func (d *defaultProcessReporterManager) New(conn Connection) ProcessReporter {
	reporter := &defaultProcessReporter{
		ch:           make(chan struct{}),
		connectionID: d.nextID.Add(1),
	}
	var host string
	if endpoint, err := url.Parse(conn.GetURL()); err == nil {
		host = endpoint.Host
	}
	windowStart := time.Now()
	reporter.collector.Go(func() { reporter.collectMetrics(host, d.period, windowStart) })
	return reporter
}

// defaultProcessReporter aggregates processing durations and errors for each reporting window.
type defaultProcessReporter struct {
	operations          int64
	errors              int64
	totalProcessingTime time.Duration
	peakProcessingTime  time.Duration
	connectionID        int64
	ch                  chan struct{}
	collector           sync.WaitGroup
	m                   sync.Mutex
}

// Report records the processing time and outcome of a received message.
func (r *defaultProcessReporter) Report(read time.Time, err error) {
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

// Close stops the metrics collector and returns once it has logged the final window's operations, if any.
func (r *defaultProcessReporter) Close() {
	close(r.ch)
	r.collector.Wait()
}

// collectMetrics logs the metrics of each window with operations. A window ends when the collector sees the next
// period boundary pass or the reporter close, whichever it sees first.
func (r *defaultProcessReporter) collectMetrics(host string, period time.Duration, windowStart time.Time) {
	timer := time.NewTimer(time.Until(windowStart.Truncate(period).Add(period)))
	defer timer.Stop()

	for closed := false; !closed; {
		select {
		case <-r.ch:
			closed = true
		case <-timer.C:
			timer.Reset(time.Until(time.Now().Truncate(period).Add(period)))
		}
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
	}
}

func operationsPerSecond(operations int64, windowStart, windowEnd time.Time) float64 {
	elapsed := windowEnd.Sub(windowStart).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float64(operations) / elapsed
}
