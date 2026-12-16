package gateway

import (
	"errors"
	"os"
	"testing"
)

func TestVMLaunchCgroupResidentAnon(t *testing.T) {
	t.Parallel()
	system := newFakeVMCgroupSystem()
	group, err := prepareVMLaunchCgroupWithSystem(system, "/delegated", testCgroupVMID, 768<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := group.CloseFD(); err != nil {
		t.Fatal(err)
	}
	child := system.root.children[group.name]
	child.files["memory.current"] = "524288"
	if got, err := group.ResidentAnon(); got != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing memory.stat = %d, %v", got, err)
	}
	child.files["memory.stat"] = "anon 65536\nfile 458752\n"
	if got, err := group.ResidentAnon(); got != 65536 || err != nil {
		t.Fatalf("resident anonymous bytes = %d, %v", got, err)
	}
	if child.closeCount != 3 {
		t.Fatalf("closed %d child descriptors, want launch and both reads", child.closeCount)
	}
	replacement := system.newChildNode()
	replacement.files["memory.stat"] = "anon 4096\n"
	system.root.children[group.name] = replacement
	if got, err := group.ResidentAnon(); got != 0 || !errors.Is(err, errCgroupPathChanged) {
		t.Fatalf("replacement cgroup = %d, %v", got, err)
	}
	system.root.children[group.name] = child
	if err := group.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if got, err := group.ResidentAnon(); got != 0 || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("cleaned up cgroup = %d, %v", got, err)
	}
}

func TestParseCgroupAnon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input string
		want        uint64
		invalid     bool
	}{
		{
			name: "only anon bytes count",
			input: "file 8192\nshmem 4096\nanon 1048576\nanon_thp 524288\n" +
				"active_anon 1048576\ninactive_anon 0\nswapcached 512\nkernel 16384\n",
			want: 1 << 20,
		},
		{name: "zero anonymous pages", input: "anon 0"},
		{name: "spacing", input: "anon\t    123\n", want: 123},
		{name: "largest byte count", input: "anon 18446744073709551615", want: ^uint64(0)},
		{name: "empty", invalid: true},
		{name: "missing field", input: "file 1024\nshmem 1024", invalid: true},
		{name: "similar field", input: "anon_thp 1024", invalid: true},
		{name: "missing value", input: "anon", invalid: true},
		{name: "extra field", input: "anon 1 kB", invalid: true},
		{name: "fractional", input: "anon 1.5", invalid: true},
		{name: "negative", input: "anon -1", invalid: true},
		{name: "plus sign", input: "anon +1", invalid: true},
		{name: "nonnumeric", input: "anon unknown", invalid: true},
		{name: "number overflow", input: "anon 18446744073709551616", invalid: true},
		{name: "duplicate", input: "anon 1\nanon 2", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseCgroupAnon(tc.input)
			if tc.invalid {
				if got != 0 || !errors.Is(err, errInvalidCgroupState) {
					t.Fatalf("invalid accounting accepted: %d, %v", got, err)
				}

				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseCgroupAnon = %d, %v; want %d, nil", got, err, tc.want)
			}
		})
	}
}
