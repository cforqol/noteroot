package nrclient

import (
	"context"
	"time"
)

// SetSleepForTest replaces the retry backoff wait.
func SetSleepForTest(f func(context.Context, time.Duration)) { sleep = f }

// ResetSleepForTest restores the real backoff wait.
func ResetSleepForTest() { sleep = realSleep }
