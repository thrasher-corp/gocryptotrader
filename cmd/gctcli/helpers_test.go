package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestFormatTimeUTC(t *testing.T) {
	t.Parallel()
	date := time.Date(2026, 1, 15, 1, 0, 0, 0, time.UTC)
	for _, zone := range []*time.Location{
		time.UTC,
		time.FixedZone("AEDT", 11*60*60),
		time.FixedZone("-03", -3*60*60),
		time.FixedZone("+0545", 5*60*60+45*60),
	} {
		t.Run(zone.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, "2026-01-15 01:00:00 UTC", formatTimeUTC(date.In(zone)), "formatTimeUTC should give the date in UTC")
		})
	}
}
