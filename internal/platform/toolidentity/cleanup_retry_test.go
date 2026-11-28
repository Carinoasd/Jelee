package toolidentity

import (
	"errors"
	"testing"
	"time"
)

func TestRetryCleanup(t *testing.T) {
	busy := errors.New("file in use")
	cases := []struct {
		name      string
		goos      string
		failures  int
		wantCalls int
		wantErr   bool
	}{
		{"linux succeeds", "linux", 0, 1, false},
		{"linux never retries", "linux", 3, 1, true},
		{"windows released after two tries", "windows", 2, 3, false},
		{"windows stays busy", "windows", 100, len(cleanupRetryDelays) + 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls, slept := 0, time.Duration(0)
			err := retryCleanup(c.goos, func() error {
				calls++
				if calls <= c.failures {
					return busy
				}
				return nil
			}, func(d time.Duration) { slept += d })
			if calls != c.wantCalls || (err != nil) != c.wantErr {
				t.Fatalf("calls=%d err=%v, want calls=%d err=%v", calls, err, c.wantCalls, c.wantErr)
			}
			if c.goos != "windows" && slept != 0 {
				t.Fatalf("slept %v on %s", slept, c.goos)
			}
			if c.wantErr && c.goos == "windows" && slept != 750*time.Millisecond {
				t.Fatalf("total wait %v, want 750ms", slept)
			}
		})
	}
}
