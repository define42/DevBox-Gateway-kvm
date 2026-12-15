package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/buildinfo"
	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
)

const maxPerformanceReportVMs = 64

// The diagnostic schema is an explicit allowlist, not a serialization of VM,
// Config or the process environment. In particular it excludes owner/name,
// image paths, error details, credentials and private connection addresses.
type performanceReport struct {
	Version               int                   `json:"version"`
	GeneratedAt           time.Time             `json:"generatedAt"`
	SampleIntervalSeconds float64               `json:"sampleIntervalSeconds"`
	Scope                 string                `json:"scope"`
	Truncated             bool                  `json:"truncated"`
	VMs                   []performanceReportVM `json:"vms"`
	Notes                 []string              `json:"notes"`
	Application           buildinfo.Info        `json:"application"`
	RDPLoginEvents        []rdpDiagnosticEvent  `json:"rdpLoginEvents"`
}

type performanceReportVM struct {
	ID          string        `json:"id"`
	State       string        `json:"state"`
	Performance VMPerformance `json:"performance"`
}

func (s *Server) perf(w http.ResponseWriter, r *http.Request) {
	_, session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	report, err := s.performanceReport(r.Context(), session.owner, r.URL.Query().Get("vm"))
	if err != nil {
		status, message := backendError(err)
		http.Error(w, message, status)

		return
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		http.Error(w, "Performance is temporarily unavailable.", http.StatusServiceUnavailable)

		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="devbox-performance.json"`)
	}
	_, _ = w.Write(data)
}

func (s *Server) performanceReport(ctx context.Context, owner, id string) (performanceReport, error) {
	report := performanceReport{
		Version: 1, Scope: "current-user", SampleIntervalSeconds: telemetry.Interval.Seconds(),
		VMs: []performanceReportVM{}, Notes: performanceReportNotes(),
		Application: buildinfo.Current(), RDPLoginEvents: s.rdpDiagnostics.snapshot(owner, id, false),
	}
	vms, err := s.config.Backend.List(ctx, owner)
	if err != nil {
		return report, err
	}
	// Filter even when a backend accidentally returns a mixed-owner inventory.
	owned := make([]VM, 0)
	for _, vm := range vms {
		if vm.Owner == owner && (id == "" || vm.ID == id) {
			owned = append(owned, vm)
		}
	}
	if id != "" && len(owned) == 0 {
		return report, ErrNotFound
	}
	slices.SortFunc(owned, func(a, b VM) int { return strings.Compare(a.ID, b.ID) })
	if len(owned) > maxPerformanceReportVMs {
		report.Truncated = true
		owned = owned[:maxPerformanceReportVMs]
	}
	for _, vm := range owned {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		performance, err := s.performanceForVM(ctx, owner, vm)
		// A desktop can be deleted between listing and the ownership-checked
		// snapshot. Omit it, but retain normal 404 semantics for explicit IDs.
		if errors.Is(err, ErrNotFound) && id == "" {
			continue
		}
		if err != nil {
			return report, err
		}
		report.VMs = append(report.VMs, performanceReportVM{ID: vm.ID, State: vm.State, Performance: performance})
	}
	report.GeneratedAt = time.Now().UTC()

	return report, nil
}

func performanceReportNotes() []string {
	return []string{
		"Read-only cached snapshots, not a benchmark. Reproduce the lag while connected over RDP, " +
			"then collect several reports at least 5 seconds apart.",
		"Only the signed-in user's VMs are included, including for administrators. " +
			"VM IDs and measurements remain in this report; review it before sharing.",
		"sampleIntervalSeconds at report level is the nominal export period. Per-VM sampleIntervalSeconds " +
			"is the actual interval used for rates. Null means unavailable, not zero.",
		"Use live samples for diagnosis. Starting/unavailable need time to collect; stale means exports " +
			"stopped arriving. stopped is not live. Lifetime counters reset when the VM worker restarts. " +
			"Inventory and telemetry are sampled separately, so their states may briefly differ.",
		"CPU percent is host-process CPU including guest execution and encoding: 100% is one host CPU. " +
			"Resident bytes is worker RSS, not guest application memory or guest free memory.",
		"memoryStats counts current KVM mappings. Huge page share uses mapped bytes in 2 MiB and 1 GiB pages. " +
			"KVM faults and TLB flushes are summed across vCPUs. Minor and major faults describe the host VM process. " +
			"Missing counters and incomplete totals are null.",
		"vcpuStats reports rates for each virtual CPU over the measured interval. cpuPercent includes " +
			"guest execution and host work on that vCPU thread. KVM can handle many exits without " +
			"returning to userspace. Halt polling and waiting are measured in milliseconds per second. " +
			"Null fields indicate missing counters or insufficient samples. Rates restart after a guest reset.",
		"requestedEncoder is configuration; encoder is the actual active RDP backend. " +
			"Software H.264 uses the bundled pure Go encoder. Empty means no active encoder.",
		"FPS and payload bytes/second aggregate server sends across viewers, not displayed FPS or link capacity. " +
			"Idle desktops legitimately send few frames. Payload bytes exclude transport overhead.",
		"network reports RDP bytes at the VM endpoint, including negotiation, TLS and all channels, " +
			"excluding TCP/IP overhead and guest networking. Sent is VM to client (download); received is client to VM " +
			"(upload). Mbps uses decimal megabits per second. Totals span reconnects until VM restart; " +
			"rates need two samples. A null network means unavailable or unsupported worker telemetry.",
		"encodeMs and writeMs are interval averages, not percentiles. Encode time excludes capture/conversion. " +
			"ACK is the slowest current viewer's smoothed send-to-ACK turnaround, " +
			"not pure network or input-to-display latency.",
		"wheelLatency measures time from wheel receipt to sending the first changed or substantial AVC frame " +
			"published after input to that viewer. Substantial means at least four changed 16x16 blocks covering " +
			"at least 1/16 of the picture. Unrelated changes may qualify. Client display time is excluded.",
		"wheelLatency p50Ms and p95Ms use the last 128 successful observations per metric across viewers. " +
			"Lifetime totals count completed waits (samples), extra wheel steps during waits (merged) and " +
			"waits reaching one second (timeouts). Percentiles are null until a wait completes.",
		"pipeline separates virtio transfer/flush, framebuffer capture and colour conversion. Times are interval " +
			"service-time averages, not CPU time or percentiles. Stages have different operation counts; do not add " +
			"their means to estimate frame latency. A null pipeline means unsupported worker telemetry.",
		"pipeline flush includes resource pixel conversion and synchronous publication, not RDP encoding. " +
			"fullRefreshesPerSecond counts forced image initialization, not every full-screen damaged region. " +
			"convertMs includes bitmap comparison/packing when bitmap is active.",
		"pipeline ackBlockedMsPerSecond sums writer-observed pending-frame waits beyond normal pacing; " +
			"it can exceed 1000 with multiple viewers. outstandingAcks is the latest writer-observed aggregate; " +
			"both can lag ACK events during blocked transport writes. " +
			"Geometry is zero when unknown or more than one viewer is connected.",
		"This report does not measure guest disk latency, guest GPU usage, host contention or client decoding/display " +
			"delays. It cannot prove a root cause on its own. Optional administrator CPU profiling is separate " +
			"and never starts when this endpoint is read.",
		"Reports include at most 64 VMs in ID order. If truncated is true, request /perf?vm=<id> for another VM.",
		"application describes the running gateway binary, not the report schema version or an installed file. " +
			"Development builds report devel; commit/build metadata is included when available.",
		"rdpLoginEvents contains recent gateway RDP negotiation/login stages attributable to your routing grant. " +
			"Failures before a grant is identified are visible only in the administrator diagnostic download. " +
			"The rolling log holds at most 512 events across all connections and resets on gateway restart. " +
			"Credentials, routing tokens, client addresses, raw packets and raw error text are never included.",
		"A terminal session_proxy event can include proxyOperation and proxyError. proxyOperation identifies the " +
			"first failing I/O observed by the relay: front is the RDP client and backend is the VM. It does not " +
			"prove which endpoint initiated closure because cancellation and simultaneous failures can select either " +
			"operation. proxyError is a fixed category and never contains raw error text.",
		"Client Info validation failures include a fixed reason code, such as empty_password or " +
			"unsupported_security_flags. A failure at client_info_validation is a rejection before the " +
			"password authenticator is called, not evidence that a directory password check failed.",
		"performance.rdpSessions retains the worker's last four ended RDP sessions, including failures before " +
			"desktop activation. Wait at least five seconds after a failure for the next cached sample. " +
			"Entries survive disconnects and idle samples but reset on worker restart. sequence is worker-local, " +
			"not a gateway attemptId; correlate by VM and UTC timestamp. Only fixed stages and sanitized error " +
			"categories are included, with an optional fixed reason for dynamic-channel capability rejection. " +
			"frame_write can mean the client closed while a frame was being sent, not an encoding failure. " +
			"An absent field can mean no recorded attempts or an older worker; " +
			"deploy the update and restart the affected VM to enable instrumentation.",
	}
}
