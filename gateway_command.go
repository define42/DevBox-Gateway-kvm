package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/cert"
	"github.com/define42/DevBox-Gateway-kvm/internal/config"
	"github.com/define42/DevBox-Gateway-kvm/internal/gateway"
	"github.com/define42/DevBox-Gateway-kvm/internal/rdp/avc"
	"github.com/define42/DevBox-Gateway-kvm/internal/usernet"
)

var errCommandUsage = errors.New("invalid command arguments")

func runServe(ctx context.Context, args []string, output io.Writer) error {
	return runServeWithHostCheck(ctx, args, output, nil)
}

func runServeWithHostCheck(
	ctx context.Context, args []string, output io.Writer, checkHost func(string) error,
) (serveErr error) {
	options, err := readServeOptions(args, output)
	if err != nil {
		return err
	}
	// Refuse unsupported hosts before creating state or starting TLS maintenance.
	if checkHost == nil {
		checkHost = func(root string) error { return checkServeHost(root, options.manager.WorkerLimits) }
	}
	if err := checkHost(options.manager.CgroupRoot); err != nil {
		return err
	}
	manager, config := options.manager, options.gateway
	state, err := gateway.OpenGatewayState(ctx, manager.DataDir)
	if err != nil {
		// Contention is temporary. Keep it separate from host setup failures.
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("%w (run accounts init on first setup)", err)
		}

		return fmt.Errorf("%w: open gateway state: %w", errHostRequirements, err)
	}
	defer func() { serveErr = errors.Join(serveErr, state.Close()) }()
	if err := serveIdentity(manager.DataDir, &config, options.certificates); err != nil {
		return err
	}
	backend, err := state.NewManager(manager)
	if err != nil {
		config.TLSManager.Close()

		return err
	}
	defer func() { serveErr = errors.Join(serveErr, backend.Close()) }()
	defer config.TLSManager.Close()
	config.Accounts = backend.Accounts()
	config.Backend = backend
	//nolint:contextcheck // Persist RP binding at startup before serving a cancellable request.
	server, err := gateway.New(config)
	if err != nil {
		return err
	}
	log.Printf("Gateway: https://%s (HTTPS and RDP share %s)", config.PublicAddress, config.ListenAddr)

	return server.Serve(ctx)
}

// serveOptions keeps environment loading and argument parsing separate from startup I/O.
type serveOptions struct {
	manager      gateway.ManagerConfig
	gateway      gateway.Config
	certificates cert.Options
}

// Parse storage sizes only after flags have overridden environment values.
type serveSizeFlag struct {
	name, key string
	target    *int64
	raw       string
}

// readServeOptions applies defaults, then environment values, then explicit flags.
func readServeOptions(args []string, output io.Writer) (serveOptions, error) {
	s := config.NewSettings()
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.Usage = func() {
		fmt.Fprintln(output, "Usage: devbox-kvm serve [flags]")
		fmt.Fprintln(output, "Configuration is read from environment variables; explicit flags override them.")
		flags.PrintDefaults()
	}
	var options serveOptions
	sizes := []serveSizeFlag{
		{name: "vm-disk-max-size", key: config.VM_DISK_MAX_SIZE, target: &options.manager.MaxDiskBytes},
		{name: "vm-disk-budget", key: config.VM_DISK_BUDGET, target: &options.manager.DiskBudgetBytes},
		{name: "storage-min-free", key: config.STORAGE_MIN_FREE, target: &options.manager.MinFreeBytes},
	}
	bindServeFlags(flags, s, &options, sizes)
	cpuQuota := flags.String("vm-cpu-quota-percent", s.Get(config.VM_CPU_QUOTA_PERCENT),
		s.Description(config.VM_CPU_QUOTA_PERCENT)+" [VM_CPU_QUOTA_PERCENT]")
	ioMax := flags.String("vm-io-max", s.Get(config.VM_IO_MAX), s.Description(config.VM_IO_MAX)+" [VM_IO_MAX]")
	if err := parseCommand(flags, args); err != nil {
		return serveOptions{}, err
	}
	limits, err := gateway.ParseWorkerLimits(*cpuQuota, *ioMax)
	if err != nil {
		return serveOptions{}, fmt.Errorf("worker resource limits: %s: %w", err.Error(), errCommandUsage)
	}
	options.manager.WorkerLimits = limits
	for _, size := range sizes {
		if size.key != config.VM_DISK_MAX_SIZE && size.raw == "auto" {
			continue
		}
		value, err := config.ParseByteSize(size.raw)
		if err != nil {
			return serveOptions{}, fmt.Errorf("%s (-%s): %s: %w", size.key, size.name, err.Error(), errCommandUsage)
		}
		*size.target = value
	}
	if err := usernet.ValidateDestinationPolicy(
		options.manager.NetworkPolicy, options.manager.NetworkAllowCIDRs,
	); err != nil {
		return serveOptions{}, fmt.Errorf("VM_NETWORK_POLICY/VM_NETWORK_ALLOW_CIDRS: %s: %w", err.Error(), errCommandUsage)
	}
	if _, err := avc.ResolveQP(options.manager.H264QP); err != nil {
		return serveOptions{}, fmt.Errorf("H264_QP (-h264-qp): %s: %w", err.Error(), errCommandUsage)
	}
	if (options.gateway.AttestationCA == "") != (options.gateway.AllowedAAGUIDs == "") {
		return serveOptions{}, fmt.Errorf(
			"set FIDO_ATTESTATION_CA and FIDO_ALLOWED_AAGUIDS together to restrict key models: %w", errCommandUsage,
		)
	}
	if options.manager.BaseImage != "" {
		options.gateway.DesktopImage = filepath.Base(options.manager.BaseImage)
	}
	options.gateway.DesktopCPUs = options.manager.CPUs
	options.gateway.DesktopMemoryMiB = options.manager.MemoryMiB
	options.gateway.MaxImageUploadBytes = options.manager.MaxImageUploadBytes

	return options, nil
}

// Keep legacy flags as overrides; defaults and descriptions live in internal/config.
func bindServeFlags(flags *flag.FlagSet, s *config.Settings, options *serveOptions, sizes []serveSizeFlag) {
	description := func(key string) string { return s.Description(key) + " [" + key + "]" }
	stringFlag := func(target *string, name, key string) {
		flags.StringVar(target, name, s.Get(key), description(key))
	}
	intFlag := func(target *int, name, key string) {
		flags.IntVar(target, name, s.Int(key), description(key))
	}
	boolFlag := func(target *bool, name, key string) {
		flags.BoolVar(target, name, s.Bool(key), description(key))
	}
	durationFlag := func(target *time.Duration, name, key string) {
		flags.DurationVar(target, name, s.Duration(key), description(key))
	}
	stringFlag(&options.manager.DataDir, "state", config.DATA_ROOT_DIR)
	stringFlag(&options.manager.BaseImage, "image", config.BASE_IMAGE)
	stringFlag(&options.manager.NetworkPolicy, "vm-network-policy", config.VM_NETWORK_POLICY)
	stringFlag(&options.manager.NetworkAllowCIDRs, "vm-network-allow-cidrs", config.VM_NETWORK_ALLOW_CIDRS)
	options.manager.H264QP = flags.Int("h264-qp", s.Int(config.H264_QP), description(config.H264_QP))
	boolFlag(&options.manager.RDPBitmapOnly, "rdp-bitmap-only", config.GATEWAY_RDP_BITMAP_ONLY)
	boolFlag(&options.manager.VMProfiling, "vm-profiling", config.GATEWAY_VM_PROFILING)
	stringFlag(&options.manager.Keyboard, "keyboard", config.VM_KEYBOARD)
	intFlag(&options.manager.CPUs, "cpus", config.VM_VCPU_COUNT)
	intFlag(&options.manager.MemoryMiB, "memory", config.VM_MEMORY_MIB)
	intFlag(&options.manager.MemoryBudgetMiB, "memory-budget", config.VM_MEMORY_BUDGET_MIB)
	intFlag(&options.manager.MemoryOverheadMiB, "memory-overhead", config.VM_MEMORY_OVERHEAD_MIB)
	stringFlag(&options.manager.CgroupRoot, "vm-cgroup-root", config.VM_CGROUP_ROOT)
	for i := range sizes {
		stringFlag(&sizes[i].raw, sizes[i].name, sizes[i].key)
	}
	intFlag(&options.manager.MaxVMsPerUser, "max-vms-per-user", config.MAX_VDI_PER_USER)
	intFlag(&options.manager.MaxCreations, "max-creations", config.MAX_CONCURRENT_CREATIONS)
	intFlag(&options.manager.MaxRunning, "max-running", config.MAX_RUNNING_VMS)
	flags.Int64Var(
		&options.manager.MaxImageUploadBytes,
		"image-upload-limit",
		s.Int64(config.IMAGE_UPLOAD_MAX_BYTES),
		description(config.IMAGE_UPLOAD_MAX_BYTES),
	)
	durationFlag(&options.gateway.CreationTimeout, "vm-create-timeout", config.VM_CREATE_TIMEOUT)
	durationFlag(&options.manager.StartTimeout, "vm-start-timeout", config.VM_START_TIMEOUT)
	durationFlag(&options.manager.StopTimeout, "vm-stop-timeout", config.VM_STOP_TIMEOUT)
	durationFlag(&options.gateway.UploadTimeout, "image-upload-timeout", config.IMAGE_UPLOAD_TIMEOUT)
	durationFlag(&options.gateway.SessionTTL, "session-ttl", config.SESSION_TTL)
	intFlag(&options.gateway.MaxSessions, "max-sessions", config.MAX_SESSIONS)
	intFlag(&options.gateway.MaxConnections, "max-connections", config.MAX_CONCURRENT_CONNECTIONS)
	intFlag(&options.gateway.MaxHandshakes, "max-handshakes", config.MAX_HANDSHAKES)
	intFlag(&options.gateway.MaxConnectionsPerIP, "max-connections-per-ip", config.MAX_CONNECTIONS_PER_IP)
	intFlag(&options.gateway.MaxHandshakesPerIP, "max-handshakes-per-ip", config.MAX_HANDSHAKES_PER_IP)
	intFlag(&options.gateway.ConnectionRateLimit, "connection-rate-limit", config.CONNECTION_RATE_LIMIT)
	intFlag(&options.gateway.ConnectionRateLimitPerIP, "connection-rate-limit-per-ip", config.CONNECTION_RATE_LIMIT_PER_IP)
	durationFlag(&options.gateway.HandshakeTimeout, "handshake-timeout", config.HANDSHAKE_TIMEOUT)
	stringFlag(&options.gateway.ListenAddr, "listen", config.LISTEN_ADDR)
	stringFlag(&options.gateway.PublicAddress, "public-address", config.PUBLIC_ADDRESS)
	stringFlag(&options.gateway.CertFile, "tls-cert", config.CERT_FILE)
	stringFlag(&options.gateway.KeyFile, "tls-key", config.KEY_FILE)
	boolFlag(&options.certificates.ACME, "acme", config.ACME_ENABLE)
	stringFlag(&options.certificates.ACMEEmail, "acme-email", config.ACME_EMAIL)
	stringFlag(&options.certificates.ACMECA, "acme-ca", config.ACME_CA)
	stringFlag(&options.gateway.AttestationCA, "fido-attestation-ca", config.FIDO_ATTESTATION_CA)
	stringFlag(&options.gateway.AllowedAAGUIDs, "fido-allowed-aaguids", config.FIDO_ALLOWED_AAGUIDS)
}

func parseCommand(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %w", errCommandUsage)
	}

	return nil
}

func serveIdentity(state string, c *gateway.Config, options cert.Options) error {
	if (c.CertFile == "") != (c.KeyFile == "") {
		return fmt.Errorf("CERT_FILE (-tls-cert) and KEY_FILE (-tls-key) must be supplied together: %w", errCommandUsage)
	}
	if options.ACME && c.CertFile != "" {
		return fmt.Errorf("choose ACME or a supplied TLS certificate/key pair: %w", errCommandUsage)
	}
	host, _, err := net.SplitHostPort(c.PublicAddress)
	if err != nil {
		return fmt.Errorf("public address needs a hostname and port: %w", errCommandUsage)
	}
	options.Hostname, options.StateDir = host, state
	options.CertFile, options.KeyFile = c.CertFile, c.KeyFile
	c.TLSManager, err = cert.New(options)
	if err != nil {
		return fmt.Errorf("configure gateway TLS: %w", err)
	}
	if options.ACME {
		log.Printf("Gateway TLS: ACME for %s; public TCP 443 must reach this listener", host)
	} else if options.CertFile == "" {
		log.Printf("Gateway TLS: persistent self-signed certificate in %s", state)
	}
	c.CertFile, c.KeyFile = "", ""

	return nil
}

// createPrivateFile publishes a complete private file without replacing a path.
func createPrivateFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".devbox-kvm-*")
	if err != nil {
		return err
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}

	return os.Link(file.Name(), path)
}
