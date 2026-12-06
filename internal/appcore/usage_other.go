//go:build !darwin && !linux

package appcore

import "time"

// SampleProcessUsage returns explicit Unknown metrics on platforms without
// rusage support.
func SampleProcessUsage(prevCPU time.Duration, prevWall time.Time) (UsageReading, time.Duration, time.Time) {
	return UsageReading{
		CPUStatus: MetricUnknown,
		RSSStatus: MetricUnknown,
		Source:    "unsupported",
	}, prevCPU, prevWall
}
