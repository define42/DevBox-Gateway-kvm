package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/cert"
	"github.com/define42/DevBox-Gateway-kvm/internal/config"
	"github.com/define42/DevBox-Gateway-kvm/internal/gateway"
)

func clearServeEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range config.NewSettings().Keys() {
		// Setenv registers restoration of the original environment at cleanup.
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeDefaultWorkerConfiguration(t *testing.T) {
	clearServeEnvironment(t)
	options, err := readServeOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.manager.VMProfiling {
		t.Fatal("VM profiling must be disabled by default")
	}
	if options.manager.RDPBitmapOnly {
		t.Fatal("RDP bitmap-only mode must be disabled by default")
	}
	if options.manager.MemoryOverheadMiB != 512 || options.manager.CgroupRoot != "" {
		t.Fatal("unexpected default worker memory isolation configuration")
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeDefaultVMDiskSize(t *testing.T) {
	clearServeEnvironment(t)
	options, err := readServeOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.manager.MaxDiskBytes != gateway.DefaultMaxDiskBytes {
		t.Fatalf(
			"default VM disk size = %d, want %d",
			options.manager.MaxDiskBytes,
			gateway.DefaultMaxDiskBytes,
		)
	}
	if options.manager.DiskBudgetBytes != 0 || options.manager.MinFreeBytes != 0 {
		t.Fatal("storage admission should use automatic limits by default")
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeEnvironmentConfiguration(t *testing.T) {
	clearServeEnvironment(t)
	for key, value := range map[string]string{
		"DATA_ROOT_DIR": "/srv/desktops", "BASE_IMAGE": "/srv/images/desktop.qcow2",
		"H264_QP": "28", "GATEWAY_RDP_BITMAP_ONLY": "true",
		"VM_KEYBOARD": "dk", "VM_VCPU_COUNT": "6",
		"VM_MEMORY_MIB":        "8192",
		"VM_MEMORY_BUDGET_MIB": "32768", "MAX_VDI_PER_USER": "5", "MAX_RUNNING_VMS": "8", "MAX_CONCURRENT_CREATIONS": "3",
		"VM_DISK_MAX_SIZE": "750GiB", "VM_DISK_BUDGET": "2TiB", "STORAGE_MIN_FREE": "15GB",
		"VM_MEMORY_OVERHEAD_MIB": "1024", "VM_CGROUP_ROOT": "/sys/fs/cgroup/devbox/workers",
		"IMAGE_UPLOAD_MAX_BYTES": "42949672960", "IMAGE_UPLOAD_TIMEOUT": "45m",
		"VM_CREATE_TIMEOUT": "40m", "VM_START_TIMEOUT": "50s", "VM_STOP_TIMEOUT": "25s", "SESSION_TTL": "4h",
		"MAX_SESSIONS": "250", "MAX_CONCURRENT_CONNECTIONS": "64", "LISTEN_ADDR": "0.0.0.0:9443",
		"MAX_HANDSHAKES": "48", "MAX_CONNECTIONS_PER_IP": "24", "MAX_HANDSHAKES_PER_IP": "6",
		"CONNECTION_RATE_LIMIT": "100", "CONNECTION_RATE_LIMIT_PER_IP": "12", "HANDSHAKE_TIMEOUT": "15s",
		"PUBLIC_ADDRESS": "desktop.example.com:443", "CERT_FILE": "/tls/cert.pem", "KEY_FILE": "/tls/key.pem",
		"ACME_ENABLE": "false", "ACME_EMAIL": "admin@example.com", "ACME_CA": "staging",
		"FIDO_ATTESTATION_CA": "/tls/fido-roots.pem", "FIDO_ALLOWED_AAGUIDS": "11111111-2222-3333-4444-555555555555",
	} {
		t.Setenv(key, value)
	}
	options, err := readServeOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	qp := 28
	want := serveOptions{
		manager: gateway.ManagerConfig{
			MemoryOverheadMiB: 1024, CgroupRoot: "/sys/fs/cgroup/devbox/workers",
			DataDir: "/srv/desktops", BaseImage: "/srv/images/desktop.qcow2",
			Keyboard: "dk",
			H264QP:   &qp, RDPBitmapOnly: true, NetworkPolicy: "internet",
			CPUs: 6, MemoryMiB: 8192, MemoryBudgetMiB: 32768, MaxVMsPerUser: 5, MaxRunning: 8, MaxCreations: 3,
			MaxDiskBytes: 750 << 30, MaxImageUploadBytes: 40 << 30,
			DiskBudgetBytes: 2 << 40, MinFreeBytes: 15_000_000_000,
			StartTimeout: 50 * time.Second, StopTimeout: 25 * time.Second,
		},
		gateway: gateway.Config{
			AttestationCA: "/tls/fido-roots.pem", AllowedAAGUIDs: "11111111-2222-3333-4444-555555555555",
			ListenAddr: "0.0.0.0:9443", PublicAddress: "desktop.example.com:443",
			CertFile: "/tls/cert.pem", KeyFile: "/tls/key.pem", DesktopImage: "desktop.qcow2",
			DesktopCPUs: 6, DesktopMemoryMiB: 8192, MaxImageUploadBytes: 40 << 30,
			CreationTimeout: 40 * time.Minute,
			UploadTimeout:   45 * time.Minute, SessionTTL: 4 * time.Hour, MaxSessions: 250, MaxConnections: 64,
			MaxHandshakes: 48, MaxConnectionsPerIP: 24, MaxHandshakesPerIP: 6,
			ConnectionRateLimit: 100, ConnectionRateLimitPerIP: 12, HandshakeTimeout: 15 * time.Second,
		},
		certificates: cert.Options{ACMEEmail: "admin@example.com", ACMECA: "staging"},
	}
	if !reflect.DeepEqual(options, want) {
		t.Fatalf("environment configuration:\n got %#v\nwant %#v", options, want)
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeEnvironmentEnablesBooleanSettings(t *testing.T) {
	clearServeEnvironment(t)
	t.Setenv("ACME_ENABLE", "true")
	t.Setenv("GATEWAY_RDP_BITMAP_ONLY", "true")
	t.Setenv("GATEWAY_VM_PROFILING", "true")
	options, err := readServeOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !options.certificates.ACME || !options.manager.RDPBitmapOnly ||
		!options.manager.VMProfiling {
		t.Fatalf("boolean environment settings not applied: %#v", options)
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeFlagsOverrideEnvironment(t *testing.T) {
	clearServeEnvironment(t)
	for key, value := range map[string]string{
		"FIDO_ATTESTATION_CA": "/tls/fido-roots.pem", "FIDO_ALLOWED_AAGUIDS": "11111111-2222-3333-4444-555555555555",
		"VM_VCPU_COUNT": "8", "VM_MEMORY_BUDGET_MIB": "32768", "ACME_ENABLE": "true",
		"VM_DISK_MAX_SIZE": "malformed", "VM_DISK_BUDGET": "0", "STORAGE_MIN_FREE": "",
		"VM_MEMORY_OVERHEAD_MIB": "1024", "VM_CGROUP_ROOT": "/delegated/env-workers",
		"IMAGE_UPLOAD_MAX_BYTES": "42949672960", "IMAGE_UPLOAD_TIMEOUT": "45m",
		"MAX_CONCURRENT_CONNECTIONS": "64", "MAX_HANDSHAKES": "48", "MAX_CONNECTIONS_PER_IP": "24",
		"MAX_HANDSHAKES_PER_IP": "6", "CONNECTION_RATE_LIMIT": "100", "CONNECTION_RATE_LIMIT_PER_IP": "12",
		"HANDSHAKE_TIMEOUT":       "15s",
		"GATEWAY_RDP_BITMAP_ONLY": "true",
		"GATEWAY_VM_PROFILING":    "true",
	} {
		t.Setenv(key, value)
	}
	options, err := readServeOptions([]string{
		"-fido-attestation-ca=/new-roots.pem", "-cpus=3", "-memory-budget=0", "-acme=false",
		"-vm-disk-max-size=600GiB", "-vm-disk-budget=900GB", "-storage-min-free=4GiB",
		"-memory-overhead=768", "-vm-cgroup-root=/delegated/flag-workers",
		"-image-upload-limit=10737418240", "-image-upload-timeout=20m",
		"-fido-allowed-aaguids=22222222-2222-3333-4444-555555555555",
		"-max-connections=80", "-max-handshakes=40", "-max-connections-per-ip=20", "-max-handshakes-per-ip=5",
		"-connection-rate-limit=120", "-connection-rate-limit-per-ip=10", "-handshake-timeout=12s",
		"-rdp-bitmap-only=false", "-vm-profiling=false",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.gateway.AttestationCA != "/new-roots.pem" ||
		options.gateway.AllowedAAGUIDs != "22222222-2222-3333-4444-555555555555" {
		t.Fatalf("string overrides not applied: %#v", options)
	}
	if options.manager.CPUs != 3 || options.manager.MemoryBudgetMiB != 0 || options.certificates.ACME ||
		options.manager.RDPBitmapOnly || options.manager.VMProfiling {
		t.Fatalf("integer/boolean overrides not applied: %#v", options)
	}
	if options.manager.MaxImageUploadBytes != 10<<30 || options.gateway.UploadTimeout != 20*time.Minute {
		t.Fatalf("byte/duration overrides not applied: %#v", options)
	}
	if options.manager.MaxDiskBytes != 600<<30 {
		t.Fatalf("VM disk size override = %d, want %d", options.manager.MaxDiskBytes, int64(600<<30))
	}
	if options.manager.DiskBudgetBytes != 900_000_000_000 || options.manager.MinFreeBytes != 4<<30 {
		t.Fatal("storage admission flags did not override malformed environment values")
	}
	if options.manager.MemoryOverheadMiB != 768 || options.manager.CgroupRoot != "/delegated/flag-workers" {
		t.Fatal("worker memory isolation flags did not override environment")
	}
	if options.gateway.DesktopCPUs != 3 || options.gateway.MaxImageUploadBytes != 10<<30 {
		t.Fatalf("derived settings ignored explicit flags: %#v", options.gateway)
	}
	if options.gateway.MaxConnections != 80 || options.gateway.MaxHandshakes != 40 ||
		options.gateway.MaxConnectionsPerIP != 20 || options.gateway.MaxHandshakesPerIP != 5 ||
		options.gateway.ConnectionRateLimit != 120 || options.gateway.ConnectionRateLimitPerIP != 10 ||
		options.gateway.HandshakeTimeout != 12*time.Second {
		t.Fatalf("connection admission overrides not applied: %#v", options.gateway)
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeAutomaticStorageLimits(t *testing.T) {
	clearServeEnvironment(t)
	t.Setenv(config.VM_DISK_BUDGET, "1TiB")
	t.Setenv(config.STORAGE_MIN_FREE, "5GB")
	options, err := readServeOptions([]string{"-vm-disk-budget=auto", "-storage-min-free=auto"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.manager.DiskBudgetBytes != 0 || options.manager.MinFreeBytes != 0 {
		t.Fatal("auto flags did not clear the configured storage limits")
	}
	for _, invalid := range []string{"-vm-disk-max-size=auto", "-vm-disk-budget=automatic", "-storage-min-free=0"} {
		if _, err := readServeOptions([]string{invalid}, io.Discard); !errors.Is(err, errCommandUsage) {
			t.Fatalf("invalid storage flag %q returned %v", invalid, err)
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeRejectsInvalidVMDiskSize(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "blank", value: ""},
		{name: "zero", value: "0"},
		{name: "negative", value: "-1GB"},
		{name: "fraction", value: "1.5GB"},
		{name: "overflow", value: "9223372036854775808"},
	}
	for _, key := range []string{config.VM_DISK_MAX_SIZE, config.VM_DISK_BUDGET, config.STORAGE_MIN_FREE} {
		for _, tt := range tests {
			t.Run(key+"/"+tt.name, func(t *testing.T) {
				clearServeEnvironment(t)
				t.Setenv(key, tt.value)
				_, err := readServeOptions(nil, io.Discard)
				if !errors.Is(err, errCommandUsage) || !strings.Contains(err.Error(), key) {
					t.Fatalf("readServeOptions error = %v, want command usage naming %s", err, key)
				}
			})
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeEnvironmentRejectsUnsafeAuthentication(t *testing.T) {
	for _, test := range []struct {
		name string
		env  map[string]string
	}{
		{name: "missing roots", env: map[string]string{
			"FIDO_ALLOWED_AAGUIDS": "11111111-2222-3333-4444-555555555555",
		}},
		{name: "missing models", env: map[string]string{
			"FIDO_ATTESTATION_CA": "/tls/roots.pem",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearServeEnvironment(t)
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			if err := runServe(t.Context(), nil, io.Discard); !errors.Is(err, errCommandUsage) {
				t.Fatalf("unsafe environment accepted: %v", err)
			}
		})
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeHelpDocumentsEnvironment(t *testing.T) {
	clearServeEnvironment(t)
	var output bytes.Buffer
	if _, err := readServeOptions([]string{"-help"}, &output); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help: %v", err)
	}
	if !strings.HasPrefix(output.String(), "Usage: devbox-kvm serve [flags]\n") {
		t.Fatalf("help does not identify the executable: %q", output.String())
	}
	for _, text := range []string{
		"-h264-qp", "min 0, max 51", "lower = higher quality/more bandwidth", "higher = more compression",
		"-rdp-bitmap-only", "bitmap output for compatibility diagnosis",
	} {
		if !strings.Contains(output.String(), text) {
			t.Errorf("help omits configuration text %q", text)
		}
	}
	for _, key := range config.NewSettings().Keys() {
		if !strings.Contains(output.String(), "["+key+"]") {
			t.Errorf("help omits %s", key)
		}
	}
}

//nolint:paralleltest // Verifies environment defaults and explicit flag precedence.
func TestServeH264QPConfiguration(t *testing.T) {
	for _, test := range []struct {
		name    string
		env     string
		args    []string
		want    int
		invalid bool
	}{
		{name: "default", want: 20},
		{name: "minimum", env: "0", want: 0},
		{name: "maximum", env: "51", want: 51},
		{name: "custom", env: "28", want: 28},
		{name: "trimmed", env: " 28 ", want: 28},
		{name: "malformed uses default", env: "invalid", want: 20},
		{name: "flag minimum overrides environment", env: "28", args: []string{"-h264-qp=0"}, want: 0},
		{name: "flag overrides invalid environment", env: "52", args: []string{"-h264-qp=28"}, want: 28},
		{name: "environment below minimum", env: "-1", invalid: true},
		{name: "environment above maximum", env: "52", invalid: true},
		{name: "flag below minimum", args: []string{"-h264-qp=-1"}, invalid: true},
		{name: "flag above maximum", args: []string{"-h264-qp=52"}, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearServeEnvironment(t)
			if test.env != "" {
				t.Setenv(config.H264_QP, test.env)
			}
			options, err := readServeOptions(test.args, io.Discard)
			if test.invalid {
				if !errors.Is(err, errCommandUsage) || !strings.Contains(err.Error(), "H264_QP") ||
					!strings.Contains(err.Error(), "51") {
					t.Fatalf("invalid QP error = %v, want named setting and range", err)
				}

				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if options.manager.H264QP == nil || *options.manager.H264QP != test.want {
				t.Fatalf("QP = %v, want %d", options.manager.H264QP, test.want)
			}
		})
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeBitmapOnlyStillValidatesH264QP(t *testing.T) {
	clearServeEnvironment(t)
	t.Setenv(config.GATEWAY_RDP_BITMAP_ONLY, "true")
	t.Setenv(config.H264_QP, "52")
	_, err := readServeOptions(nil, io.Discard)
	if !errors.Is(err, errCommandUsage) || !strings.Contains(err.Error(), config.H264_QP) {
		t.Fatalf("invalid bitmap-only QP error = %v, want named command usage error", err)
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeRDPBitmapOnlyConfiguration(t *testing.T) {
	for _, test := range []struct {
		name string
		env  string
		args []string
		want bool
	}{
		{name: "default"},
		{name: "environment enables", env: "true", want: true},
		{name: "flag enables over environment", env: "false", args: []string{"-rdp-bitmap-only"}, want: true},
		{name: "flag disables over environment", env: "true", args: []string{"-rdp-bitmap-only=false"}},
		{name: "malformed environment uses default", env: "invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearServeEnvironment(t)
			if test.env != "" {
				t.Setenv(config.GATEWAY_RDP_BITMAP_ONLY, test.env)
			}
			options, err := readServeOptions(
				test.args,
				io.Discard,
			)
			if err != nil {
				t.Fatal(err)
			}
			if options.manager.RDPBitmapOnly != test.want {
				t.Fatalf("RDPBitmapOnly = %t, want %t", options.manager.RDPBitmapOnly, test.want)
			}
		})
	}
}

func TestFIDODeploymentSettings(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"compose.yaml", ".env.example", "packaging/devbox-kvm.env"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{config.FIDO_ATTESTATION_CA, config.FIDO_ALLOWED_AAGUIDS} {
			want := name + "="
			if path == "compose.yaml" {
				want = name + `: "${` + name + `-}"`
			}
			if !bytes.Contains(data, []byte(want)) {
				t.Errorf("%s is missing %s", path, want)
			}
		}
	}
}

func TestServeRDPBitmapOnlyDeploymentForwarding(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		path string
		want string
	}{
		{path: "compose.yaml", want: `GATEWAY_RDP_BITMAP_ONLY: "${GATEWAY_RDP_BITMAP_ONLY-false}"`},
		{path: ".env.example", want: "GATEWAY_RDP_BITMAP_ONLY=false"},
	} {
		data, err := os.ReadFile(test.path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(test.want)) {
			t.Errorf("%s does not forward the bitmap-only default", test.path)
		}
	}
}

//nolint:paralleltest // Verifies that retired environment variables have no effect.
func TestServeIgnoresRemovedEnvironment(t *testing.T) {
	clearServeEnvironment(t)
	t.Setenv("H264_ENCODER", "")
	t.Setenv("H264_SLICES", "")
	t.Setenv("RDP_PROFILE", "")
	var args []string
	want, err := readServeOptions(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, value string }{
		{"H264_ENCODER", "software"},
		{"H264_ENCODER", "auto"},
		{"H264_ENCODER", "invalid"},
		{"H264_SLICES", "1"},
		{"H264_SLICES", "4"},
		{"H264_SLICES", "invalid"},
		{"RDP_PROFILE", "office"},
		{"RDP_PROFILE", "smooth"},
		{"RDP_PROFILE", "invalid"},
	} {
		t.Run(test.name+"="+test.value, func(t *testing.T) {
			t.Setenv(test.name, test.value)
			got, err := readServeOptions(args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if config.NewSettings().Has(test.name) || !reflect.DeepEqual(got, want) {
				t.Fatalf("retired %s environment variable changed configuration", test.name)
			}
		})
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeNetworkDestinationPolicy(t *testing.T) {
	clearServeEnvironment(t)
	options, err := readServeOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.manager.NetworkPolicy != "internet" || options.manager.NetworkAllowCIDRs != "" {
		t.Fatal("managed default permits unexpected network destinations")
	}
	t.Setenv(config.VM_NETWORK_POLICY, "allowlist")
	t.Setenv(config.VM_NETWORK_ALLOW_CIDRS, "10.20.0.0/16")
	options, err = readServeOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.manager.NetworkPolicy != "allowlist" || options.manager.NetworkAllowCIDRs != "10.20.0.0/16" {
		t.Fatal("network policy environment was ignored")
	}
	options, err = readServeOptions([]string{
		"-vm-network-policy=internet", "-vm-network-allow-cidrs=192.168.2.10/32",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.manager.NetworkPolicy != "internet" || options.manager.NetworkAllowCIDRs != "192.168.2.10/32" {
		t.Fatal("network policy flags did not override environment")
	}
	for _, args := range [][]string{
		{"-vm-network-policy=unrestricted"},
		{"-vm-network-allow-cidrs=::1/128"},
		{"-vm-network-allow-cidrs=0.0.0.0/0"},
		{"-vm-network-allow-cidrs=10.0.0.1/24"},
	} {
		_, err := readServeOptions(args, io.Discard)
		if !errors.Is(err, errCommandUsage) {
			t.Fatalf("invalid policy accepted: %v; %v", args, err)
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeRejectsRemovedFlags(t *testing.T) {
	clearServeEnvironment(t)
	for _, arg := range []string{
		"-auth-file=local.json", "-ldap-url=ldaps://example.com",
		"-gpu-3d=true", "-gpu-3d=false", "-h264-slices=4", "-rdp-profile=smooth", "-encoder=software",
	} {
		_, err := readServeOptions([]string{arg}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
			t.Fatalf("removed flag %s: got %v, want unknown flag error", arg, err)
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeWorkerResourceLimits(t *testing.T) {
	clearServeEnvironment(t)
	t.Setenv(config.VM_CPU_QUOTA_PERCENT, "150")
	t.Setenv(config.VM_IO_MAX, "8:0 rbps=1048576")
	options, err := readServeOptions(nil, io.Discard)
	want, parseErr := gateway.ParseWorkerLimits("150", "8:0 rbps=1048576")
	if err != nil || parseErr != nil || options.manager.WorkerLimits != want {
		t.Fatalf("environment worker limits = %#v, %v", options.manager.WorkerLimits, err)
	}
	t.Setenv(config.VM_CPU_QUOTA_PERCENT, "invalid")
	if _, err := readServeOptions(nil, io.Discard); !errors.Is(err, errCommandUsage) {
		t.Fatalf("malformed CPU limit = %v", err)
	}
	t.Setenv(config.VM_IO_MAX, "8:0 wbps=0")
	args := []string{"-vm-cpu-quota-percent=0"}
	if _, err := readServeOptions(args, io.Discard); !errors.Is(err, errCommandUsage) {
		t.Fatalf("malformed I/O limit = %v", err)
	}
	options, err = readServeOptions(append(args, "-vm-io-max="), io.Discard)
	if err != nil || options.manager.WorkerLimits != (gateway.WorkerLimits{}) {
		t.Fatalf("explicit overrides = %#v, %v", options.manager.WorkerLimits, err)
	}
}
