package gateway

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ResidentAnon reads anonymous bytes charged to this launch. Sandboxed workers
// disable process dumps, so the gateway cannot rely on /proc/PID/smaps_rollup.
func (c *vmLaunchCgroup) ResidentAnon() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return 0, os.ErrClosed
	}
	child, err := c.root.OpenChild(c.name, c.identity)
	if err != nil {
		return 0, err
	}
	data, readErr := child.ReadFile("memory.stat")
	if err := errors.Join(readErr, child.Close()); err != nil {
		return 0, err
	}

	return parseCgroupAnon(data)
}

// memory.stat reports anon in bytes. Related counters such as anon_thp
// describe subsets of anon and must not be added to it.
func parseCgroupAnon(data string) (uint64, error) {
	var resident uint64
	var found bool
	for line := range strings.SplitSeq(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "anon" {
			continue
		}
		if found || len(fields) != 2 {
			return 0, fmt.Errorf("%w: invalid memory.stat anon field %q", errInvalidCgroupState, line)
		}
		value, err := parseMemoryNumber(fields[1])
		if err != nil {
			return 0, fmt.Errorf("%w: invalid memory.stat anon value: %w", errInvalidCgroupState, err)
		}
		resident, found = value, true
	}
	if !found {
		return 0, fmt.Errorf("%w: missing memory.stat anon field", errInvalidCgroupState)
	}

	return resident, nil
}
