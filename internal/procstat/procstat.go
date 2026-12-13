package procstat

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

const procStatPath = "/proc/%d/stat"

const procStatStartTimeFieldIndex = 19

func PidStartTicks(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf(procStatPath, pid))
	if err != nil {
		return 0, fmt.Errorf("read /proc/%d/stat: %w", pid, err)
	}
	return parseStartTicks(string(data))
}

func parseStartTicks(stat string) (uint64, error) {
	commEnd := strings.LastIndexByte(stat, ')')
	if commEnd < 0 || commEnd+2 > len(stat) {
		return 0, fmt.Errorf("stat has no comm field: %q", truncateStat(stat))
	}
	rest := strings.Fields(stat[commEnd+1:])
	if len(rest) <= procStatStartTimeFieldIndex {
		return 0, fmt.Errorf("too few stat fields (%d)", len(rest))
	}
	ticks, err := strconv.ParseUint(rest[procStatStartTimeFieldIndex], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse starttime %q: %w", rest[procStatStartTimeFieldIndex], err)
	}
	return ticks, nil
}

func truncateStat(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}
