//go:build darwin || linux

package appcore

import (
	"runtime"
	"syscall"
	"time"
)

// SampleProcessUsage reads self process RSS and CPU delta via getrusage,
// returning explicit Partial/Unknown availability statuses (never coercing
// unmeasured values to 0/Known).
func SampleProcessUsage(prevCPU time.Duration, prevWall time.Time) (UsageReading, time.Duration, time.Time) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return UsageReading{
			CPUStatus: MetricUnknown,
			RSSStatus: MetricUnknown,
			Source:    "rusage_error",
		}, prevCPU, prevWall
	}

	rssBytes := uint64(0)
	rssStatus := MetricUnknown
	if ru.Maxrss > 0 {
		rssBytes = uint64(ru.Maxrss)
		if runtime.GOOS == "linux" {
			rssBytes *= 1024
		}
		// Self process peak RSS excludes child CLI subprocesses.
		rssStatus = MetricPartial
	}

	cpuTime := time.Duration(ru.Utime.Sec)*time.Second + time.Duration(ru.Utime.Usec)*time.Microsecond +
		time.Duration(ru.Stime.Sec)*time.Second + time.Duration(ru.Stime.Usec)*time.Microsecond
	now := time.Now()

	cpuStatus := MetricUnknown
	cpuPercent := 0.0
	nextCPU, nextWall := prevCPU, prevWall
	if prevWall.IsZero() {
		nextCPU, nextWall = cpuTime, now
	} else if wallDelta := now.Sub(prevWall); wallDelta >= 100*time.Millisecond {
		cpuDelta := cpuTime - prevCPU
		if cpuDelta >= 0 {
			cores := runtime.NumCPU()
			if cores < 1 {
				cores = 1
			}
			cpuPercent = (float64(cpuDelta) / float64(wallDelta)) * 100.0 / float64(cores)
			cpuStatus = MetricPartial
		}
		nextCPU, nextWall = cpuTime, now
	}

	return UsageReading{
		CPUPercent: cpuPercent,
		CPUStatus:  cpuStatus,
		RSSBytes:   rssBytes,
		RSSStatus:  rssStatus,
		Source:     "rusage_self",
	}, nextCPU, nextWall
}
