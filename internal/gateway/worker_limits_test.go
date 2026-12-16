package gateway

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestParseWorkerLimits(t *testing.T) {
	t.Parallel()
	for _, quota := range []string{"", "-1", "6401", "1.5", "max", "200%"} {
		if _, err := ParseWorkerLimits(quota, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted quota %q: %v", quota, err)
		}
	}
	for _, rule := range []string{
		"8:0", "disk rbps=123", "8:-1 rbps=1", "8:0 10", "0:0 rbps=12", "8:0 rbps=0", "8:0 wbps=max",
		"8:0 riops=12 riops=13", "8:0 read=42", "8:0 rbps=98,8:0 wbps=17", "8:0 wbps=65\n8:16 rbps=77",
		"8:0 riops=4294967295", "8:0 wbps=18446744073709551615", "8:0 wbps=1,", "8:0 rbps=001",
	} {
		if _, err := ParseWorkerLimits("0", rule); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted io.max %q: %v", rule, err)
		}
	}
	limits, err := ParseWorkerLimits("0", "")
	if err != nil || limits != (WorkerLimits{}) {
		t.Fatalf("default limits = %#v, %v", limits, err)
	}
}

func TestWorkerLimitsRequireDelegationAndReadback(t *testing.T) {
	t.Parallel()
	const ioRule = "8:0 rbps=4096 wiops=23, 259:16 wbps=1048576"
	const readback = "259:16 rbps=max wbps=1048576 riops=max wiops=max\n8:0 rbps=4096 wbps=max riops=max wiops=23\n"
	limits, err := ParseWorkerLimits("150", ioRule)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, controllers, subtree, cpu, io, denied string
		wantError, preflightError                   bool
	}{
		{name: "both controllers"},
		{name: "missing CPU", controllers: "memory pids io", preflightError: true},
		{name: "missing IO", controllers: "memory cpu pids", preflightError: true},
		{name: "CPU not delegated", subtree: "memory pids io", preflightError: true},
		{name: "IO not delegated", subtree: "memory pids cpu", preflightError: true},
		{name: "CPU denied", denied: "cpu.max", wantError: true},
		{name: "IO denied", denied: "io.max", wantError: true},
		{name: "wrong quota", cpu: "160000 100000", wantError: true},
		{name: "wrong period", cpu: "150000 120000", wantError: true},
		{name: "wrong device", io: strings.ReplaceAll(readback, "8:0", "8:1"), wantError: true},
		{name: "missing device", io: "8:0 rbps=4096 wiops=23\n", wantError: true},
		{name: "dropped limit", io: strings.ReplaceAll(readback, "wiops=23", "wiops=max"), wantError: true},
		{name: "duplicate device", io: readback + readback, wantError: true},
		{name: "duplicate limit", io: strings.ReplaceAll(readback, "wiops=23", "wiops=1 wiops=23"), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			system := newFakeVMCgroupSystem()
			system.root.files["cgroup.controllers"] = "cpu io memory pids"
			system.root.files["cgroup.subtree_control"] = "cpu io memory pids"
			if tc.controllers != "" {
				system.root.files["cgroup.controllers"] = tc.controllers
			}
			if tc.subtree != "" {
				system.root.files["cgroup.subtree_control"] = tc.subtree
			}
			system.mutateChild = func(node *fakeVMCgroupNode) {
				node.files["cpu.max"] = "max 100000"
				node.files["io.max"] = ""
			}
			if tc.denied != "" {
				system.writeErrors[tc.denied] = os.ErrPermission
			}
			if tc.cpu != "" {
				system.writeValues["cpu.max"] = tc.cpu
			}
			system.writeValues["io.max"] = readback
			if tc.io != "" {
				system.writeValues["io.max"] = tc.io
			}
			err := limits.validateRoot(system, "/delegated")
			if (err != nil) != tc.preflightError || (err != nil && !errors.Is(err, ErrCgroupUnavailable)) {
				t.Fatalf("controller validation = %v", err)
			}
			group, err := limits.prepare(system, "/delegated", testCgroupVMID, 768<<20)
			if tc.preflightError || tc.wantError {
				if !errors.Is(err, ErrCgroupUnavailable) || group != nil || len(system.root.children) != 0 {
					t.Fatalf("failed to prevent launch and clean up: %v, %v", group, err)
				}

				return
			}
			if err != nil {
				t.Fatal(err)
			}
			child := system.root.children[group.name]
			if strings.Join(child.ioWrites, ", ") != ioRule {
				t.Fatalf("io.max writes = %q", child.ioWrites)
			}
			if child.files["cpu.max"] != "150000 100000" {
				t.Fatalf("CPU quota = %q", child.files["cpu.max"])
			}
			if err := group.Cleanup(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
