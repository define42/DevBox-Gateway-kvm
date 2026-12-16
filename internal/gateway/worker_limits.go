package gateway

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// WorkerLimits holds optional per-worker cgroup controls. The zero value leaves
// CPU and I/O policy to the parent cgroup. Memory and task limits always apply.
type WorkerLimits struct {
	cpuMax string
	ioMax  string
}

// ParseWorkerLimits validates explicit settings after CLI overrides. Invalid
// values must never silently remove a resource limit.
func ParseWorkerLimits(cpuPercent, ioMax string) (WorkerLimits, error) {
	var limits WorkerLimits
	percent, err := strconv.ParseUint(cpuPercent, 10, 16)
	if err != nil || percent > 6400 {
		return limits, fmt.Errorf("%w: VM_CPU_QUOTA_PERCENT must be an integer from 0 to 6400", ErrInvalid)
	}
	if percent != 0 {
		// 100% is one CPU for a 100 ms period, expressed in microseconds.
		limits.cpuMax = fmt.Sprintf("%d 100000", percent*1000)
	}
	if ioMax == "" {
		return limits, nil
	}
	// Bound the number of devices so kernel readback fits our 4 KiB limit.
	if len(ioMax) > maxCgroupControlBytes || strings.Count(ioMax, ",") >= 16 || strings.ContainsAny(ioMax, "\r\n") {
		return WorkerLimits{}, fmt.Errorf("%w: VM_IO_MAX requires at most 16 devices on one line", ErrInvalid)
	}
	seen := make(map[string]bool)
	for rule := range strings.SplitSeq(ioMax, ",") {
		fields := strings.Fields(rule)
		if len(fields) < 2 || !validIODevice(fields[0]) || seen[fields[0]] {
			return WorkerLimits{}, fmt.Errorf("%w: VM_IO_MAX requires distinct MAJOR:MINOR devices with limits", ErrInvalid)
		}
		seen[fields[0]] = true
		keys := make(map[string]bool)
		for _, field := range fields[1:] {
			key, value, _ := strings.Cut(field, "=")
			maximum := uint64(math.MaxInt64)
			switch key {
			case "riops", "wiops":
				maximum = math.MaxUint32 - 1
			case "rbps", "wbps":
			default:
				return WorkerLimits{}, fmt.Errorf("%w: VM_IO_MAX accepts rbps, wbps, riops and wiops", ErrInvalid)
			}
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil || n == 0 || n > maximum || strconv.FormatUint(n, 10) != value || keys[key] {
				return WorkerLimits{}, fmt.Errorf("%w: VM_IO_MAX needs one positive decimal limit for %s", ErrInvalid, key)
			}
			keys[key] = true
		}
		if limits.ioMax != "" {
			limits.ioMax += ","
		}
		limits.ioMax += strings.Join(fields, " ")
	}

	return limits, nil
}

func validIODevice(device string) bool {
	major, minor, ok := strings.Cut(device, ":")
	if !ok {
		return false
	}
	// Linux dev_t uses 12 bits for the major and 20 bits for the minor.
	maj, err := strconv.ParseUint(major, 10, 12)
	if err != nil || maj == 0 || strconv.FormatUint(maj, 10) != major {
		return false
	}
	minorID, err := strconv.ParseUint(minor, 10, 20)

	return err == nil && strconv.FormatUint(minorID, 10) == minor
}

func (limits WorkerLimits) configureIO(directory vmCgroupDirectory) error {
	if limits.ioMax == "" {
		return nil
	}
	for rule := range strings.SplitSeq(limits.ioMax, ",") {
		if err := directory.WriteFile("io.max", rule); err != nil {
			return fmt.Errorf("write io.max: %w", err)
		}
	}
	actual, err := directory.ReadFile("io.max")
	if err != nil {
		return fmt.Errorf("verify io.max: %w", err)
	}
	// Kernel lines are keyed by device. Order is unspecified and omitted
	// limits can be reported as max. Check every requested field and device.
	for rule := range strings.SplitSeq(limits.ioMax, ",") {
		device, wanted, _ := strings.Cut(rule, " ")
		found := false
		for line := range strings.SplitSeq(actual, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || fields[0] != device {
				continue
			}
			if found || !matchesIOFields(wanted, fields[1:]) {
				return fmt.Errorf("%w: verify io.max readback for %s", errInvalidCgroupState, device)
			}
			found = true
		}
		if !found {
			return fmt.Errorf("%w: missing io.max readback for %s", errInvalidCgroupState, device)
		}
	}

	return nil
}

func matchesIOFields(wanted string, actual []string) bool {
	values := make(map[string]string)
	for _, field := range actual {
		key, value, ok := strings.Cut(field, "=")
		if !ok || value == "" || values[key] != "" {
			return false
		}
		values[key] = value
	}
	for field := range strings.SplitSeq(wanted, " ") {
		key, value, _ := strings.Cut(field, "=")
		if values[key] != value {
			return false
		}
	}

	return true
}
