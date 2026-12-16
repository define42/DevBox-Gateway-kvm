package virtio

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"log"
	"math/big"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/audio"
	"github.com/define42/DevBox-Gateway-kvm/internal/rdp"
	"github.com/define42/DevBox-Gateway-kvm/internal/rdp/avc"
	rdpdamage "github.com/define42/DevBox-Gateway-kvm/internal/rdp/damage"
	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
	"golang.org/x/sys/unix"
)

const (
	rdpResizeDelay   = 150 * time.Millisecond
	rdpH264Slices    = 4
	rdpBaseFrameRate = 30

	rdpStageNegotiation = "negotiation"
	rdpStageAudio       = "audio"
	rdpStageDisplay     = "display_control"
	rdpStageGraphics    = "graphics"
	rdpStagePointer     = "pointer"
	rdpStageSessionRead = "session_read"
	rdpStageFrameWrite  = "frame_write"
	rdpStageAudioWrite  = "audio_write"
)

var (
	errRDPQP              = errors.New("rdp: H.264 QP must be between 0 and 51 and requires H.264")
	errRDPListener        = errors.New("rdp: an inherited abstract Unix listener is required")
	errRDPGatewayIdentity = errors.New("rdp: a valid gateway process identity is required")
	errRDPGatewayParent   = errors.New("rdp: gateway parent identity changed")
	errRDPPeerIdentity    = errors.New("rdp: connection peer is not the gateway")
)

type rdpBackendStageError struct {
	stage string
	err   error
}

func (e *rdpBackendStageError) Error() string { return e.err.Error() }
func (e *rdpBackendStageError) Unwrap() error { return e.err }

func withRDPBackendStage(stage string, err error) error {
	if err == nil {
		return nil
	}
	var staged *rdpBackendStageError
	if errors.As(err, &staged) {
		return err
	}

	return &rdpBackendStageError{stage: stage, err: err}
}

func rdpBackendStage(err error, fallback string) string {
	var staged *rdpBackendStageError
	if errors.As(err, &staged) {
		return staged.stage
	}
	if stage, ok := rdp.DiagnosticStage(err); ok {
		return stage
	}

	return fallback
}

type rdpBackendTrace struct{ stage string }

func (t *rdpBackendTrace) observe(stage string) { t.stage = stage }

func rdpFrameStage(graphics bool) string {
	if graphics {
		return rdpStageGraphics
	}

	return rdpStageFrameWrite
}

func rdpFrameTerminalError(session *rdp.Session, err error) error {
	return withRDPBackendStage(rdpFrameStage(session.GraphicsReady()), err)
}

func rdpOriginatingError(readErr, writerErr error) error {
	if writerErr != nil && (errors.Is(readErr, io.EOF) || errors.Is(readErr, net.ErrClosed)) {
		return writerErr
	}

	return readErr
}

// RDPConfig selects the gateway listener, identity, server certificate, H.264
// AVC420 graphics, and audio playback.
type RDPConfig struct {
	// Listener must be an inherited Linux abstract Unix listener. The display
	// owns it on success; the caller retains ownership on failure.
	Listener   net.Listener
	GatewayPID int
	GatewayUID uint32
	TLS        *tls.Config
	H264       bool
	H264QP     *int // Nil selects QP 20; 0..51, with lower values using more bandwidth for higher quality.
	Audio      bool
	Stats      bool
	Telemetry  *telemetry.Collector // Optional process-owned performance counters.

	LockOnDisconnect bool // Send Super+L when an active desktop viewer leaves.

	// getParentPID supports same-process transport tests. It is unexported so
	// callers outside this package cannot override the live parent check.
	getParentPID func() int
}

// RDPDisplay exports the guest console to one RDP viewer at a time.
// It accepts only the authenticated parent gateway over an inherited abstract
// Unix listener. Viewer authentication and authorization belong to the gateway;
// the backend protocol does not implement account authentication or NLA.
type RDPDisplay struct {
	*framebuffer
	listener       net.Listener
	tls            *tls.Config
	h264           bool
	h264QP         int
	stats          bool
	telemetry      *telemetry.Collector
	audio          *audio.Hub
	gatewayPID     int32
	gatewayUID     uint32
	getParentPID   func() int
	connMu         sync.Mutex
	conn           net.Conn // Includes an in-progress handshake; guarded by connMu.
	wg             sync.WaitGroup
	once           sync.Once
	readyOnce      sync.Once
	ready          chan struct{}
	resizeMu       sync.Mutex
	resize         func(int, int) error
	viewer         *rdp.Session
	cursorMu       sync.Mutex
	cursor         rdpCursorState
	motions        []rdpPointerMotion
	pointerInputMu sync.Mutex

	lockOnDisconnect bool
	repaintOnConnect atomic.Bool
}

// NewRDPDisplayWithConfig enables AVC420 for capable clients when H264 is set.
// Other clients retain bitmap updates. The caller must supply an inherited
// abstract Unix listener and the expected parent gateway process identity.
func NewRDPDisplayWithConfig(options RDPConfig) (*RDPDisplay, error) {
	qp, err := avc.ResolveQP(options.H264QP)
	if err != nil || (options.H264QP != nil && !options.H264) {
		return nil, errRDPQP
	}
	listener, ok := options.Listener.(*net.UnixListener)
	if !ok || listener == nil || !isAbstractUnixAddress(listener.Addr()) {
		return nil, errRDPListener
	}
	if options.GatewayPID <= 0 || int64(options.GatewayPID) > int64(1<<31-1) {
		return nil, errRDPGatewayIdentity
	}
	getParentPID := options.getParentPID
	if getParentPID == nil {
		getParentPID = os.Getppid
	}
	if getParentPID() != options.GatewayPID {
		return nil, errRDPGatewayParent
	}
	if options.H264 {
		// Fail before opening the listener if the H.264 encoder cannot initialize.
		encoder, err := avc.NewEncoderWithOptions(1024, 768, avc.Options{
			Threads: rdpH264Slices, FrameRate: avc.FrameRate, QP: &qp,
		})
		if err != nil {
			return nil, err
		}
		log.Printf("rdp: H.264 encoder=%s base_fps=%d drag_fps=%d motion_fps=%d qp=%d",
			encoder.Backend(), rdpBaseFrameRate, avc.FrameRate, avc.FrameRate, qp)
		encoder.Close()
	}
	config := options.TLS
	if config == nil {
		certificate, err := rdpCertificate()
		if err != nil {
			return nil, err
		}

		config = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	} else {
		config = config.Clone()
		config.MinVersion = max(config.MinVersion, tls.VersionTLS12)
	}

	display := &RDPDisplay{
		lockOnDisconnect: options.LockOnDisconnect,
		framebuffer:      newFramebuffer(), listener: listener, tls: config, ready: make(chan struct{}),
		h264: options.H264, stats: options.Stats,
		h264QP:     qp,
		telemetry:  options.Telemetry,
		gatewayPID: int32(options.GatewayPID), gatewayUID: options.GatewayUID, getParentPID: getParentPID,
	}
	if options.Audio {
		display.audio = audio.NewHub()
	}
	if options.H264 {
		display.linearInterval = time.Second / rdpBaseFrameRate
	}
	display.wg.Add(1)
	go display.acceptLoop()

	return display, nil
}

func isAbstractUnixAddress(addr net.Addr) bool {
	unixAddr, ok := addr.(*net.UnixAddr)

	return ok && unixAddr.Net == "unix" && len(unixAddr.Name) > 1 && strings.HasPrefix(unixAddr.Name, "@")
}

func (d *RDPDisplay) Addr() string { return d.listener.Addr().String() }

// WaitReady waits for the first activated RDP display session. A transport
// connection or an incomplete protocol handshake does not release the wait.
// Cancellation and display shutdown take precedence over an already observed
// ready session.
func (d *RDPDisplay) WaitReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-d.done:
		return net.ErrClosed
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.done:
		return net.ErrClosed
	case <-d.ready:
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-d.done:
			return net.ErrClosed
		default:
			return nil
		}
	}
}

// SetResizeHandler attaches the guest GPU. The connected viewer controls its resolution.
func (d *RDPDisplay) SetResizeHandler(resize func(int, int) error) {
	d.resizeMu.Lock()
	defer d.resizeMu.Unlock()
	d.resize = resize
	if d.viewer != nil {
		d.resizeGuestLocked(d.viewer)
	}
}

// A disconnect clears our published pixels even if the guest keeps the
// current scanout. Consume this once in the next GPU mode request.
func (d *RDPDisplay) takeRepaintRequest() bool {
	return d.repaintOnConnect.Swap(false)
}

func (d *RDPDisplay) addResizeViewer(session *rdp.Session) {
	d.resizeMu.Lock()
	defer d.resizeMu.Unlock()
	d.viewer = session
	d.resizeGuestLocked(session)
}

func (d *RDPDisplay) removeResizeViewer(session *rdp.Session) {
	d.forgetPointerMotions(session)
	d.resizeMu.Lock()
	defer d.resizeMu.Unlock()
	if d.viewer == session {
		d.viewer = nil
	}
}

func (d *RDPDisplay) resizeClient(session *rdp.Session, size rdp.DesktopSize) error {
	resized, err := session.Resize(size.Width, size.Height)
	if err != nil {
		return err
	}
	if resized {
		d.resizeGuest(session)
	}

	return nil
}

func (d *RDPDisplay) resizeGuest(session *rdp.Session) {
	d.resizeMu.Lock()
	defer d.resizeMu.Unlock()
	if d.viewer == session {
		d.resizeGuestLocked(session)
	}
}

// resizeMu orders GPU mode requests against viewer disconnects.
// The callback must not call back into viewer management.
func (d *RDPDisplay) resizeGuestLocked(session *rdp.Session) {
	if d.resize != nil {
		width, height := session.Size()
		if err := d.resize(width, height); err != nil {
			log.Printf("rdp: guest display resize to %dx%d: %v", width, height, err)
		}
	}
}

// WritePCM receives borrowed, clocked PCM from the virtual sound card.
func (d *RDPDisplay) WritePCM(pcm []byte) {
	if d.audio != nil {
		d.audio.WritePCM(pcm)
	}
}

func (d *RDPDisplay) Close() error {
	var err error
	d.once.Do(func() {
		d.shutdown()
		if d.audio != nil {
			d.audio.Close()
		}
		if closeErr := d.listener.Close(); !errors.Is(closeErr, net.ErrClosed) {
			err = closeErr
		}
		d.connMu.Lock()
		if d.conn != nil {
			_ = d.conn.Close()
		}
		d.connMu.Unlock()
		d.wg.Wait()
	})

	return err
}

func (d *RDPDisplay) acceptLoop() {
	defer d.wg.Done()
	for {
		conn, err := d.listener.Accept()
		if err != nil {
			return
		}
		if err := d.authorizeGateway(conn); err != nil {
			_ = conn.Close()
			if errors.Is(err, errRDPGatewayParent) {
				_ = d.listener.Close()
				d.shutdown()

				return
			}

			continue
		}

		d.connMu.Lock()
		select {
		case <-d.done:
			d.connMu.Unlock()
			_ = conn.Close()

			return
		default:
		}
		if d.conn != nil {
			d.connMu.Unlock()
			_ = conn.Close()

			continue
		}
		d.conn = conn
		d.wg.Add(1)
		d.connMu.Unlock()
		go d.handleConn(conn)
	}
}

func (d *RDPDisplay) authorizeGateway(conn net.Conn) error {
	if d.getParentPID == nil || d.getParentPID() != int(d.gatewayPID) {
		return errRDPGatewayParent
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return errRDPPeerIdentity
	}
	credentials, err := rdpPeerCredentials(unixConn)
	if err != nil {
		return errors.Join(errRDPPeerIdentity, err)
	}
	if credentials.Pid != d.gatewayPID || credentials.Uid != d.gatewayUID {
		return errRDPPeerIdentity
	}

	return nil
}

func rdpPeerCredentials(conn *net.UnixConn) (*unix.Ucred, error) {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var credentials *unix.Ucred
	var optionErr error
	if err := rawConn.Control(func(fd uintptr) {
		credentials, optionErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if optionErr != nil {
		return nil, optionErr
	}
	if credentials == nil {
		return nil, errRDPPeerIdentity
	}

	return credentials, nil
}

func (d *RDPDisplay) handleConn(conn net.Conn) {
	started := time.Now()
	trace := rdpBackendTrace{stage: rdpStageNegotiation}
	defer d.wg.Done()
	defer func() {
		_ = conn.Close()
		d.connMu.Lock()
		d.conn = nil
		d.connMu.Unlock()
	}()

	err := d.serveConn(conn, &trace)
	stage := rdpBackendStage(err, trace.stage)
	d.telemetry.RecordRDPSession(stage, err, time.Since(started))
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		log.Printf("rdp: client %s: %v", conn.RemoteAddr(), err)
	}
}

func (d *RDPDisplay) serveConn(conn net.Conn, trace *rdpBackendTrace) (serveErr error) {
	conn = trackRDPBandwidth(conn, d.telemetry)
	input, _, _ := d.inputSnapshot()
	relativePointer := supportsRelativePointer(input)
	options := []rdp.AcceptOption{rdp.WithDiagnosticStage(trace.observe)}
	if relativePointer {
		options = append(options, rdp.WithRelativePointer())
	}
	session, err := rdp.Accept(conn, d.tls, 1024, 768, options...)
	if err != nil {
		return withRDPBackendStage(trace.stage, err)
	}
	defer session.Close()
	withAudio := false
	trace.observe(rdpStageAudio)
	if d.audio != nil {
		withAudio, err = session.EnableAudio()
		if err != nil {
			return withRDPBackendStage(rdpStageAudio, err)
		}
	}
	trace.observe(rdpStageDisplay)
	if _, err := session.BeginDisplayControl(); err != nil {
		return withRDPBackendStage(rdpStageDisplay, err)
	}

	trace.observe(rdpStageGraphics)
	if d.h264 {
		if _, err := session.BeginGraphics(); err != nil {
			return withRDPBackendStage(rdpStageGraphics, err)
		}
	}
	d.addResizeViewer(session)
	defer d.removeResizeViewer(session)

	// Software cursors remain in the image until the GPU supplies a shape.
	trace.observe(rdpStagePointer)
	if err := session.WritePointer(nil, 0, 0); err != nil {
		return withRDPBackendStage(rdpStagePointer, err)
	}
	trace.observe(rdpStageSessionRead)

	viewer := &rdpViewer{
		interaction: newRDPInteraction(), telemetry: d.telemetry.Connect(), refresh: make(chan struct{}, 1),
	}
	decoder := rdp.InputDecoder{AllowRelativePointer: session.RelativePointerSupported()}
	defer func() {
		d.dispatchInput(session, decoder.ReleaseAll())
		if d.lockOnDisconnect {
			// Best effort only. Release held modifiers first, then send Super+L
			// before the next viewer can take over the virtual keyboard.
			d.BlankScreen()
			d.repaintOnConnect.Store(true)
			const leftSuper = 0xffeb
			d.sendKeyEvent(true, leftSuper)
			d.sendKeyEvent(true, 'l')
			d.sendKeyEvent(false, 'l')
			d.sendKeyEvent(false, leftSuper)
		}
	}()
	stop := make(chan struct{})
	writerDone := make(chan error, 2)
	writers := 1
	completedWriters := 0
	go func() {
		err := d.writeFrames(conn, session, stop, viewer)
		writerDone <- rdpFrameTerminalError(session, err)
		_ = session.Close()
	}()
	if withAudio {
		writers++
		go func() {
			writerDone <- withRDPBackendStage(rdpStageAudioWrite, d.writeAudio(session, stop))
			_ = session.Close()
		}()
	}
	defer func() {
		close(stop)
		_ = session.Close()
		for ; completedWriters < writers; completedWriters++ {
			writerErr := <-writerDone
			if writerErr != nil && serveErr == nil {
				serveErr = writerErr
			}
		}
	}()

	relativePointerLogged := false
	for {
		data, fastPath, err := session.ReadPacket()
		if err != nil {
			readErr := withRDPBackendStage(rdpBackendStage(err, rdpStageSessionRead), err)
			select {
			case writerErr := <-writerDone:
				completedWriters++

				return rdpOriginatingError(readErr, writerErr)
			default:
			}

			return readErr
		}
		if !fastPath && (len(data) < 18 || data[14] != 28) {
			viewer.displayControl(data)

			continue
		}

		received := d.telemetry.Begin()
		events, err := decoder.Decode(data, fastPath)
		if err != nil {
			return withRDPBackendStage(rdpStageSessionRead, err)
		}
		if !relativePointerLogged && slices.ContainsFunc(events, func(event rdp.InputEvent) bool {
			return event.Kind == rdp.InputRelativePointer
		}) {
			log.Printf("rdp: relative mouse input active")
			relativePointerLogged = true
		}
		viewer.observeInput(session, received, events)
		d.dispatchInput(session, events)
	}
}

func (d *RDPDisplay) writeAudio(session *rdp.Session, stop <-chan struct{}) error {
	sub := d.audio.Subscribe()
	defer sub.Close()
	var resampler rdpAudioResampler
	changed := session.AudioChanged()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	announced := false
	for {
		if !announced && session.AudioReady() {
			log.Print("rdp: client using PCM audio (44.1 kHz, stereo, 16-bit)")
			announced = true
		}
		select {
		case <-stop:
			return nil
		case <-d.done:
			return nil
		case <-changed:
		case <-ticker.C:
			if err := session.CheckAudioTimeout(); err != nil {
				return err
			}
		case packet, ok := <-sub.Packets:
			if !ok {
				return nil
			}
			if !session.AudioCanSend() {
				resampler.reset()

				continue
			}
			if _, err := session.WriteAudio(resampler.convert(packet), packet.Timestamp); err != nil {
				return err
			}
		}
	}
}

// The packet reader and frame writer share one viewer's pacing and latency
// state. Another viewer's frame must never complete this viewer's input.
type rdpViewer struct {
	interaction *rdpInteraction
	telemetry   *telemetry.Connection
	refresh     chan struct{}
	suppressed  atomic.Bool
}

func (v *rdpViewer) observeInput(session *rdp.Session, received time.Time, events []rdp.InputEvent) {
	steps := v.interaction.observe(events)
	if steps == 0 {
		return
	}
	if v.suppressed.Load() || !session.GraphicsReady() || !session.DisplayReady() {
		v.interaction.resetWheel()

		return
	}
	v.telemetry.WheelInput(received, steps)
}

func (v *rdpViewer) displayControl(data []byte) {
	if len(data) < 18 || binary.LittleEndian.Uint16(data[2:])&15 != 7 {
		return
	}
	switch data[14] {
	case 33: // Refresh Rect: a complete repaint is always a valid response.
	case 35: // Suppress Output (minimized client).
		if len(data) < 22 || data[18] > 1 {
			return
		}
		v.suppressed.Store(data[18] == 0)
		if data[18] == 0 {
			v.interaction.resetWheel()
			v.telemetry.ResetWheel()

			return
		}
	default:
		return
	}
	requestRDPRefresh(v.refresh)
}

func requestRDPRefresh(refresh chan<- struct{}) {
	select {
	case refresh <- struct{}{}:
	default:
	}
}

func (d *RDPDisplay) writeFrames(
	conn net.Conn, session *rdp.Session, stop <-chan struct{}, viewer *rdpViewer,
) error {
	width, height := session.Size()
	bitmap, err := rdp.NewBitmapEncoder(width, height, session.BitsPerPixel)
	if err != nil {
		viewer.telemetry.Close()

		return err
	}
	writer := &rdpFrameWriter{
		session: session, bitmap: bitmap, width: width, height: height, force: true,
		h264QP:      &d.h264QP,
		interaction: viewer.interaction,
		stats: rdpFrameStats{
			enabled: d.stats, peer: conn.RemoteAddr().String(), telemetry: viewer.telemetry,
		},
	}
	writer.stats.start = writer.stats.begin()
	defer writer.shutdown()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	graphicsChanged := session.GraphicsChanged()
	interactionChanged := viewer.interaction.notification()
	displayChanged := session.DisplayChanged()
	resizeRequests := session.ResizeRequests()
	resizeTimer := time.NewTimer(time.Hour)
	resizeTimer.Stop()
	defer resizeTimer.Stop()
	var resizeDue <-chan time.Time
	var pending rdp.DesktopSize
	resizeReady := false

	// Coalesce publications while pacing or awaiting acknowledgments. Only arm
	// the timer for a pending frame; idle clients need no periodic polling.
	for {
		if resizeReady && session.DisplayReady() {
			if err := d.resizeClient(session, pending); err != nil {
				return withRDPBackendStage(rdpStageDisplay, err)
			}
			resizeReady = false
		}
		if err := writer.updateSize(); err != nil {
			return withRDPBackendStage(rdpStageFrameWrite, err)
		}
		if writer.updateGraphics(conn) {
			writer.force = true
		}
		if writer.stats.telemetry != nil {
			writer.stats.observeGraphics(session.GraphicsStats())
		}
		cursor, cursorChanged := d.cursorSnapshot()
		if session.DisplayReady() {
			// Readiness must not depend on a guest frame: boot may be waiting
			// here before any vCPU has started producing graphics.
			d.readyOnce.Do(func() { close(d.ready) })
			_, guestWidth, guestHeight := d.inputSnapshot()
			if err := writer.updatePointer(cursor, guestWidth, guestHeight); err != nil {
				return withRDPBackendStage(rdpStagePointer, err)
			}
		}
		changed, published := d.frameChanged(writer.sequence, writer.force)
		var paced <-chan time.Time
		pendingFrame := changed && session.DisplayReady() && !viewer.suppressed.Load()
		ackBlocked := pendingFrame && writer.graphics && !session.GraphicsCanSend()
		writer.stats.waiting(ackBlocked, writer.frameDeadline())
		if pendingFrame && !ackBlocked {
			paced, err = writer.writeWhenReady(d.framebuffer, timer)
			if err != nil {
				return withRDPBackendStage(rdpFrameStage(writer.graphics), err)
			}
		}
		if writer.stats.telemetry != nil {
			writer.stats.observeGraphics(session.GraphicsStats())
		}
		writer.stats.report(writer.actualSlices(), false)

		select {
		case <-stop:
			return nil
		case <-d.done:
			return nil
		case <-viewer.refresh:
			writer.force = true
		case <-published:
		case <-graphicsChanged:
		case <-interactionChanged:
		case <-cursorChanged:
		case <-displayChanged:
		case pending = <-resizeRequests:
			resizeReady = false
			resizeTimer.Reset(rdpResizeDelay)
			resizeDue = resizeTimer.C
		case <-resizeDue:
			resizeDue = nil
			resizeReady = true
		case <-paced:
		}
		timer.Stop()
	}
}

type rdpFrameWriter struct {
	interaction *rdpInteraction
	motion      rdpMotion
	session     *rdp.Session
	bitmap      *rdp.BitmapEncoder
	avc         *avc.Encoder
	frame       displayFrame
	width       int
	height      int
	graphics    bool
	h264QP      *int
	sequence    uint64
	force       bool
	nextFrame   time.Time
	lastFrame   time.Time
	pointer     rdpPointerWriter
	stats       rdpFrameStats
}

// Encoders retain geometry and the previous frame. Discard both after a resize
// so the new surface starts with a complete bitmap or an AVC keyframe.
func (w *rdpFrameWriter) updateSize() error {
	width, height := w.session.Size()
	if width == w.width && height == w.height {
		return nil
	}
	bitmap, err := rdp.NewBitmapEncoder(width, height, w.session.BitsPerPixel)
	if err != nil {
		return err
	}
	w.close()
	w.avc = nil
	w.bitmap = bitmap
	w.width, w.height = width, height
	w.force = true
	w.nextFrame = time.Time{}
	w.lastFrame = time.Time{}
	w.pointer = rdpPointerWriter{}
	w.session.ResetPointerCache()

	return nil
}

func (w *rdpFrameWriter) writeWhenReady(display *framebuffer, timer *time.Timer) (<-chan time.Time, error) {
	// Gate capture and full-picture encoding together. Publications while
	// waiting remain in the framebuffer's damage history, not an encode queue.
	deadline := w.frameDeadline()
	if delay := time.Until(deadline); delay > 0 {
		timer.Reset(delay)

		return timer.C, nil
	}
	w.lastFrame = time.Now()
	w.nextFrame = w.lastFrame.Add(w.frameInterval())
	var sent bool
	var err error
	if w.graphics {
		sent, err = w.writeGraphics(display)
	} else {
		start := w.stats.begin()
		damage := display.copyFrameChanges(&w.frame, w.force)
		w.stats.copied(w.stats.elapsed(start))
		sent, err = w.write(w.frame, damage, w.force)
	}
	if err != nil {
		return nil, err
	}
	if w.stats.measuring() {
		encoder := "bitmap"
		timing := rdp.GraphicsStats{FrameInterval: time.Second / 30}
		if w.graphics {
			encoder = string(w.avc.Backend())
			timing = w.session.GraphicsStats()
		}
		w.stats.captured(
			encoder,
			image.Pt(w.frame.width, w.frame.height),
			image.Pt(w.width, w.height),
			timing,
		)
	}
	w.force = !sent
	if sent {
		w.sequence = w.frame.seq
	}

	return nil, nil //nolint:nilnil // A nil timer channel keeps an idle writer asleep until an event.
}

func (w *rdpFrameWriter) updateGraphics(conn net.Conn) bool {
	ready := w.session.GraphicsReady()
	if ready == w.graphics {
		return false
	}
	w.graphics = ready
	if ready {
		log.Printf("rdp: client %s using H.264 AVC420 graphics", conn.RemoteAddr())
	} else {
		w.close()
		w.stats.telemetry.Encoded("bitmap", 0)
		w.stats.telemetry.Acknowledge(0)
	}

	return true
}

func (w *rdpFrameWriter) frameInterval() time.Duration {
	if w.graphics {
		frameRate := rdpBaseFrameRate
		if w.interaction.fast(w.motion.wheelAllowed()) || w.motion.active() {
			frameRate = avc.FrameRate
		}
		base := time.Second / time.Duration(frameRate)
		if w.session != nil {
			return w.session.GraphicsFrameInterval(base)
		}

		return base
	}

	return time.Second / rdpBaseFrameRate
}

// Recompute from the last capture so ACK feedback and motion can adjust
// an already scheduled frame. nextFrame supplies the initial deadline.
func (w *rdpFrameWriter) frameDeadline() time.Time {
	if !w.lastFrame.IsZero() {
		return w.lastFrame.Add(w.frameInterval())
	}

	return w.nextFrame
}

func (w *rdpFrameWriter) close() {
	w.motion = rdpMotion{}
	w.interaction.resetWheel()
	w.stats.telemetry.ResetWheel()
	if w.avc != nil {
		w.avc.Close()
		w.avc = nil
	}
}

func (w *rdpFrameWriter) shutdown() {
	w.stats.report(w.actualSlices(), true)
	w.stats.telemetry.Close()
	w.close()
}

func (w *rdpFrameWriter) actualSlices() int {
	if w.avc != nil {
		return w.avc.Threads()
	}

	return 0
}

func (w *rdpFrameWriter) write(frame displayFrame, damage []image.Rectangle, force bool) (bool, error) {
	img := &image.RGBA{Pix: frame.pix, Stride: frame.width * 4, Rect: image.Rect(0, 0, frame.width, frame.height)}
	if len(frame.pix) == 0 {
		img = image.NewRGBA(img.Rect)
	}
	if !w.graphics {
		start := w.stats.begin()
		var writeTime time.Duration
		var bytes int
		err := w.bitmap.WriteFrameDamage(img, damage, force, func(data []byte) error {
			writeStart := w.stats.begin()
			err := w.session.WriteDataPDU(2, data)
			writeTime += w.stats.elapsed(writeStart)
			bytes += len(data)

			return err
		})
		w.stats.converted(w.stats.elapsed(start) - writeTime)
		w.stats.written(writeTime)
		if err == nil {
			w.stats.sent(bytes)
		}

		return err == nil, err
	}
	created, err := w.ensureAVC()
	if err != nil {
		return false, err
	}
	force = force || created
	data, err := w.avc.EncodeDamage(img, damage, force)

	return w.writeAVC(data, err, img.Bounds(), damage, force)
}

// ensureAVC initializes outside the framebuffer lock. New encoders need every
// source pixel even when the reader has already observed the latest sequence.
func (w *rdpFrameWriter) ensureAVC() (bool, error) {
	if w.avc != nil {
		return false, nil
	}
	width, height := w.session.Size()
	encoder, err := avc.NewEncoderWithOptions(width, height, avc.Options{
		// Keep the codec clock stable across capture rate changes.
		Threads: rdpH264Slices, Measure: w.stats.measuring(), FrameRate: avc.FrameRate,
		QP: w.h264QP,
	})
	if err != nil {
		return false, err
	}
	w.avc = encoder
	log.Printf(
		"rdp: client %s H.264 encoder=%s slices=%d max_fps=%d qp=%d",
		w.stats.peer,
		encoder.Backend(),
		encoder.Threads(),
		encoder.FrameRate(),
		encoder.QP(),
	)

	return true, nil
}

func (w *rdpFrameWriter) captureAVC(display *framebuffer, force bool) ([]image.Rectangle, error) {
	start := w.stats.begin()
	consume := func(img *image.RGBA, bgrx bool, rects []image.Rectangle) error {
		if bgrx {
			return w.avc.PrepareBGRXDamage(img.Pix, img.Stride, img.Rect.Dx(), img.Rect.Dy(), rects, force)
		}

		return w.avc.PrepareDamage(img, rects, force)
	}
	damage, err := display.readFrameChanges(&w.frame, force, consume)
	// Conversion is reported separately, just as it is for the copied path.
	prepared := w.avc.LastStats()
	w.stats.copied(max(0, w.stats.elapsed(start)-prepared.Conversion-prepared.Encoding))

	return damage, err
}

func (w *rdpFrameWriter) writeGraphics(display *framebuffer) (bool, error) {
	created, err := w.ensureAVC()
	if err != nil {
		return false, err
	}
	force := w.force || created
	damage, err := w.captureAVC(display, force)
	if err != nil {
		return false, err
	}
	// captureAVC has released the publication lock; encoding and socket writes
	// only read viewer-owned I420, so guest flushes can continue independently.
	data, err := w.avc.EncodePrepared()
	source := image.Rect(0, 0, w.frame.width, w.frame.height)

	return w.writeAVC(data, err, source, damage, force)
}

func (w *rdpFrameWriter) writeAVC(
	data []byte, err error, source image.Rectangle, damage []image.Rectangle, force bool,
) (bool, error) {
	if w.stats.measuring() {
		stats := w.avc.LastStats()
		w.stats.converted(stats.Conversion)
		w.stats.encoded(string(w.avc.Backend()), stats.Encoding)
	}
	if err != nil || len(data) == 0 {
		return err == nil, err
	}
	var regions []image.Rectangle
	if !force && damage != nil {
		width, height := w.session.Size()
		output := image.Rect(0, 0, width, height)
		for _, rect := range damage {
			mapped := rdpdamage.Map(rect, source, output)
			if !mapped.Empty() {
				regions = append(regions, mapped)
			}
		}
	}

	start := w.stats.begin()
	sent, err := w.session.WriteAVC420Damage(data, regions)
	sentAt := time.Now()
	w.stats.written(w.stats.elapsed(start))
	if sent {
		w.stats.sent(len(data))
	}
	if sent && err == nil && !force {
		w.observeAVCSend(sentAt)
	}

	return sent, err
}

// Only successful, non-refresh writes with real pixel changes can complete
// a wheel observation. Unchanged captures still advance the reader sequence.
func (w *rdpFrameWriter) observeAVCSend(sentAt time.Time) {
	changed, total := w.avc.ChangedBlocks()
	w.motion.observe(w.lastFrame, sentAt, changed, total)
	if changed > 0 {
		w.stats.telemetry.WheelFrame(w.frame.publishedAt, sentAt, substantialChange(changed, total))
	}
}

func (d *RDPDisplay) dispatchInput(session *rdp.Session, events []rdp.InputEvent) {
	for _, event := range events {
		switch event.Kind {
		case rdp.InputKey:
			d.sendKeyEvent(event.Down, event.Key)
		case rdp.InputPointer:
			d.pointerInputMu.Lock()
			input, width, height := d.inputSnapshot()
			clientWidth, clientHeight := session.Size()
			x := min(int(event.X), clientWidth-1) * width / clientWidth
			y := min(int(event.Y), clientHeight-1) * height / clientHeight
			d.rememberPointerMotion(session, x, y)
			// Normalize against the same geometry used above, even if the
			// guest publishes a resized framebuffer while input is in flight.
			sendPointerEventInBounds(input, event.Buttons, uint16(x), uint16(y), width, height)
			d.pointerInputMu.Unlock()
		case rdp.InputRelativePointer:
			d.pointerInputMu.Lock()
			input, _, _ := d.inputSnapshot()
			if relative, ok := input.(RelativePointerInput); ok {
				relative.RelativePointerEvent(event.Buttons, event.DX, event.DY)
			}
			d.pointerInputMu.Unlock()
		}
	}
}

func rdpCertificate() (tls.Certificate, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "devbox-kvm console"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
