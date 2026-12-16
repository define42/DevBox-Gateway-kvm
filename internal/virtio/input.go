package virtio

import (
	"encoding/binary"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/guestmem"
	"github.com/define42/DevBox-Gateway-kvm/internal/keysyms"
	"github.com/define42/DevBox-Gateway-kvm/internal/pci"
)

const (
	inputEventQueue  = 0
	inputStatusQueue = 1
	inputNumQueues   = 2

	// InputKeyboardMMIOBase and InputPointerMMIOBase are the guest-physical
	// bases of the two virtio-input memory BARs.
	InputKeyboardMMIOBase = 0xd003_0000
	InputPointerMMIOBase  = 0xd004_0000

	inputConfigLen = 136 // struct virtio_input_config
	inputUnionOff  = 8
	inputEventLen  = 8 // struct virtio_input_event

	virtioInputDeviceID = 18

	inputCfgUnset    = 0x00
	inputCfgIDName   = 0x01
	inputCfgIDSerial = 0x02
	inputCfgIDDevids = 0x03
	inputCfgPropBits = 0x10
	inputCfgEvBits   = 0x11
	inputCfgAbsInfo  = 0x12

	busVirtual = 0x06

	evSyn = 0x00
	evKey = 0x01
	evRel = 0x02
	evAbs = 0x03
	evRep = 0x14

	synReport = 0x00

	relWheel = 0x08

	absX = 0x00
	absY = 0x01

	inputAbsMax = 32767

	keyEsc        = 1
	key1          = 2
	key2          = 3
	key3          = 4
	key4          = 5
	key5          = 6
	key6          = 7
	key7          = 8
	key8          = 9
	key9          = 10
	key0          = 11
	keyMinus      = 12
	keyEqual      = 13
	keyBackspace  = 14
	keyTab        = 15
	keyQ          = 16
	keyW          = 17
	keyE          = 18
	keyR          = 19
	keyT          = 20
	keyY          = 21
	keyU          = 22
	keyI          = 23
	keyO          = 24
	keyP          = 25
	keyLeftBrace  = 26
	keyRightBrace = 27
	keyEnter      = 28
	keyLeftCtrl   = 29
	keyA          = 30
	keyS          = 31
	keyD          = 32
	keyF          = 33
	keyG          = 34
	keyH          = 35
	keyJ          = 36
	keyK          = 37
	keyL          = 38
	keySemicolon  = 39
	keyApostrophe = 40
	keyGrave      = 41
	keyLeftShift  = 42
	keyBackslash  = 43
	keyZ          = 44
	keyX          = 45
	keyC          = 46
	keyV          = 47
	keyB          = 48
	keyN          = 49
	keyM          = 50
	keyComma      = 51
	keyDot        = 52
	keySlash      = 53
	keyRightShift = 54
	keyKPMultiply = 55
	keyLeftAlt    = 56
	keySpace      = 57
	keyCapsLock   = 58
	keyF1         = 59
	keyF2         = 60
	keyF3         = 61
	keyF4         = 62
	keyF5         = 63
	keyF6         = 64
	keyF7         = 65
	keyF8         = 66
	keyF9         = 67
	keyF10        = 68
	keyNumLock    = 69
	keyScrollLock = 70
	keyKP7        = 71
	keyKP8        = 72
	keyKP9        = 73
	keyKPMinus    = 74
	keyKP4        = 75
	keyKP5        = 76
	keyKP6        = 77
	keyKPPlus     = 78
	keyKP1        = 79
	keyKP2        = 80
	keyKP3        = 81
	keyKP0        = 82
	keyKPDot      = 83
	key102nd      = 86
	keyF11        = 87
	keyF12        = 88
	keyKPEnter    = 96
	keyKPSlash    = 98
	keySysRq      = 99
	keyHome       = 102
	keyUp         = 103
	keyPageUp     = 104
	keyLeft       = 105
	keyRight      = 106
	keyEnd        = 107
	keyDown       = 108
	keyPageDown   = 109
	keyInsert     = 110
	keyDelete     = 111
	keyRightCtrl  = 97
	keyRightAlt   = 100
	keyLeftMeta   = 125
	keyRightMeta  = 126
	keyCompose    = 127 // The PC application menu key (E0 5D).

	btnLeft   = 0x110
	btnRight  = 0x111
	btnMiddle = 0x112

	inputMaxPendingEvents = 4096
)

var errNoInputEvent = errors.New("no virtio-input event")

type inputKind int

const (
	inputKindKeyboard inputKind = iota
	inputKindTablet
)

type inputEvent struct {
	typ   uint16
	code  uint16
	value int32
}

var _ pci.CapsAndMMIO = (*InputDevice)(nil)

// InputDevice is a modern virtio-input keyboard or absolute tablet.
// Its owner starts IOThreadEntry, calls Close, and waits for the worker to return
// before releasing the guest memory supplied to the constructor.
type InputDevice struct {
	*ModernTransport

	name     string
	kind     inputKind
	irq      uint8
	mmioBase uint32

	configSelect uint8
	configSubsel uint8

	VirtQueue    [inputNumQueues]*SplitQueue
	LastAvailIdx [inputNumQueues]uint16

	mu      sync.Mutex // Configuration selectors, queue mappings and pending events.
	closed  bool
	pending []inputEvent
	buttons uint8

	kick      chan int
	done      chan struct{}
	closeOnce sync.Once
}

func (d *InputDevice) GetDeviceHeader() pci.DeviceHeader {
	return pci.DeviceHeader{
		// 0x1040 + virtio device id (18 = input). The 0x1052 id marks a
		// non-transitional device, so Linux uses the modern interface.
		DeviceID:            0x1040 + virtioInputDeviceID,
		VendorID:            0x1AF4,
		RevisionID:          1,
		ClassCode:           0x09, // Input device controller
		Subclass:            0x80, // Other input controller
		HeaderType:          0,
		SubsystemID:         0x1040 + virtioInputDeviceID,
		Command:             0x6,
		Status:              0x10,
		CapabilitiesPointer: capCommonAt,
		BAR: [6]uint32{
			d.mmioBase,
		},
		InterruptPin:  1,
		InterruptLine: d.irq,
	}
}

func (d *InputDevice) DeviceFeatures() uint64 { return 0 }

func (d *InputDevice) NumQueues() int { return inputNumQueues }

func (d *InputDevice) DeviceConfigLen() int { return inputConfigLen }

func (d *InputDevice) ReadDeviceConfig(offset uint64, data []byte) {
	cfg := d.configImage()
	zero(data)

	if offset >= uint64(len(cfg)) {
		return
	}

	end := offset + uint64(len(data))
	if end > uint64(len(cfg)) {
		end = uint64(len(cfg))
	}

	copy(data, cfg[offset:end])
}

func (d *InputDevice) WriteDeviceConfig(offset uint64, data []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for i, v := range data {
		switch offset + uint64(i) {
		case 0:
			d.configSelect = v
		case 1:
			d.configSubsel = v
		}
	}
}

func (d *InputDevice) QueueReady(idx int, q *SplitQueue) {
	if idx < 0 || idx >= inputNumQueues {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()

		return
	}
	d.VirtQueue[idx] = q
	d.LastAvailIdx[idx] = 0
	d.mu.Unlock()

	if idx == inputEventQueue {
		_ = d.flushEvents()
	}
	d.Notify(idx)
}

func (d *InputDevice) Notify(idx int) {
	select {
	case d.kick <- idx:
	default:
	}
}

// IOThreadEntry services guest queues until Close is called. The owner runs it
// once in a goroutine and is responsible for waiting for it to return.
func (d *InputDevice) IOThreadEntry() {
	log.Printf("virtio-input: %s IOThreadEntry started", d.name)

	poll := newDevicePoll(time.Millisecond)
	defer poll.timer.Stop()

	for {
		active, idx := true, -1
		select {
		case <-d.done:
			log.Printf("virtio-input: %s IOThreadEntry received done signal", d.name)

			return
		case idx = <-d.kick:
		case <-poll.interruptWake(d.ModernTransport):
		case <-poll.timer.C:
			active = false
		}
		d.drain(idx)
		poll.reset(active || d.interruptPending())
	}
}

func (d *InputDevice) drain(idx int) {
	if idx == inputStatusQueue || idx < 0 {
		for d.drainStatusQueue() == nil {
		}
	}

	if idx == inputEventQueue || idx < 0 {
		for d.flushEvents() == nil {
		}
	}

	_ = d.ReinjectIfPending()
}

// KeyEvent queues a supported keysym for a keyboard device. Tablets and unknown
// keysyms are ignored.
func (d *InputDevice) KeyEvent(down bool, keysym uint32) {
	if d.kind != inputKindKeyboard {
		return
	}

	code, ok := inputKeyCode(keysym)
	if !ok {
		return
	}

	value := int32(0)
	if down {
		value = 1
	}

	d.enqueue(inputEvent{typ: evKey, code: code, value: value}, synEvent())
}

// PointerEvent satisfies DisplayInput using default 1024x768 dimensions.
// Call PointerEventInBounds to supply the current display dimensions.
func (d *InputDevice) PointerEvent(buttonMask uint8, x, y uint16) {
	d.PointerEventInBounds(buttonMask, x, y, 1024, 768)
}

// PointerEventInBounds sends a pixel position in the current framebuffer to an
// absolute tablet, clamping positions to the framebuffer edges. Button mask bits
// 0, 1 and 2 represent left, middle and right; rising bits 3 and 4 scroll up and
// down. Wheel events are relative; pointer movement is always absolute.
// Keyboard devices and nonpositive framebuffer dimensions are ignored.
func (d *InputDevice) PointerEventInBounds(buttonMask uint8, x, y uint16, width, height int) {
	if d.kind != inputKindTablet || width <= 0 || height <= 0 {
		return
	}

	// Complete movement before reporting button changes. Linux mousedev splits
	// large moves into PS/2 packets; a button in the same report would be pressed
	// on the first partial move, before the pointer reaches the intended target.
	events := []inputEvent{
		{typ: evAbs, code: absX, value: inputAbsolutePosition(x, width)},
		{typ: evAbs, code: absY, value: inputAbsolutePosition(y, height)},
		synEvent(),
	}
	d.mu.Lock()
	events = append(events, buttonEvents(d.buttons, buttonMask)...)
	wheel := wheelEvents(d.buttons, buttonMask)
	events = append(events, wheel...)
	if len(events) > 3 {
		events = append(events, synEvent())
	}
	if len(d.pending)+len(events) > inputMaxPendingEvents && !d.compactTabletLocked(len(events)) {
		// Button transitions had to be discarded. Send all three states
		// explicitly, including releases, regardless of the previous mask.
		events = append(events[:3], buttonEvents(^buttonMask, buttonMask)...)
		events = append(events, wheel...)
		events = append(events, synEvent())
	}
	d.buttons = buttonMask
	d.enqueueLocked(events...)
	d.mu.Unlock()
	d.Notify(inputEventQueue)
}

// compactTabletLocked removes obsolete motion while keeping the position
// paired with each button or wheel report. Every tablet update begins with
// ABS_X, ABS_Y, SYN_REPORT. A prefix before the first ABS_X is already partly
// delivered and must be completed. The incoming update supplies a new position.
func (d *InputDevice) compactTabletLocked(need int) bool {
	startsUpdate := func(ev inputEvent) bool { return ev.typ == evAbs && ev.code == absX }
	partial := 0
	for partial < len(d.pending) && !startsUpdate(d.pending[partial]) {
		partial++
	}
	kept := d.pending[:partial]
	for start := partial; start < len(d.pending); {
		end := start + 1
		for end < len(d.pending) && !startsUpdate(d.pending[end]) {
			end++
		}
		if end-start > 3 {
			kept = append(kept, d.pending[start:end]...)
		}
		start = end
	}
	if len(kept)+need > inputMaxPendingEvents {
		d.pending = kept[:partial]

		return false
	}
	d.pending = kept

	return true
}

func inputAbsolutePosition(position uint16, size int) int32 {
	// Map pixel centers rather than the outside edges. Linux mousedev scales an
	// absolute maximum to width (one past the last pixel); avoiding that value
	// prevents a one-pixel offset after reaching a screen edge via mousedev.
	return int32((2*min(int(position), size-1) + 1) * inputAbsMax / (2 * size))
}

func (d *InputDevice) Read(port uint64, bytes []byte) error { return nil }

func (d *InputDevice) Write(port uint64, bytes []byte) error { return nil }

func (d *InputDevice) IOPort() uint64 { return 0 }

func (d *InputDevice) Size() uint64 { return 0 }

// Reset abandons old guest queue mappings while excluding queue consumers.
func (d *InputDevice) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.resetLocked()
}

func (d *InputDevice) resetLocked() {
	d.VirtQueue = [inputNumQueues]*SplitQueue{}
	d.LastAvailIdx = [inputNumQueues]uint16{}
	d.configSelect, d.configSubsel = 0, 0
	d.pending = nil
	d.buttons = 0
}

// Close discards pending input and signals the queue worker to stop. Repeated
// calls are safe, but Close does not wait for IOThreadEntry to return.
func (d *InputDevice) Close() error {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.closed = true
		d.resetLocked()
		close(d.done)
	})

	return nil
}

func (d *InputDevice) enqueue(events ...inputEvent) {
	d.mu.Lock()
	d.enqueueLocked(events...)
	d.mu.Unlock()

	d.Notify(inputEventQueue)
}

func (d *InputDevice) enqueueLocked(events ...inputEvent) {
	if d.closed {
		return
	}
	if len(d.pending)+len(events) > inputMaxPendingEvents {
		drop := len(d.pending) + len(events) - inputMaxPendingEvents
		if drop > len(d.pending) {
			drop = len(d.pending)
		}
		d.pending = d.pending[drop:]
	}
	d.pending = append(d.pending, events...)
}

func (d *InputDevice) popPending() (inputEvent, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.popPendingLocked()
}

func (d *InputDevice) popPendingLocked() (inputEvent, bool) {
	if len(d.pending) == 0 {
		return inputEvent{}, false
	}

	ev := d.pending[0]
	copy(d.pending, d.pending[1:])
	d.pending = d.pending[:len(d.pending)-1]

	return ev, true
}

func (d *InputDevice) flushEvents() error {
	d.mu.Lock()
	err := d.flushEventsLocked()
	d.mu.Unlock()
	if err != nil {
		return err
	}

	return d.Interrupt(inputEventQueue)
}

func (d *InputDevice) flushEventsLocked() error {
	q := d.VirtQueue[inputEventQueue]
	if q == nil {
		return ErrVQNotInit
	}

	queueSize := q.Size
	available := LoadU16(&q.Avail.Idx) - d.LastAvailIdx[inputEventQueue]
	if available == 0 || available > queueSize {
		return errNoInputEvent
	}

	ev, ok := d.popPendingLocked()
	if !ok {
		return errNoInputEvent
	}

	head := q.Avail.Ring[d.LastAvailIdx[inputEventQueue]%queueSize]
	usedLen, written := d.writeEvent(q, head, ev)
	if !written {
		d.pending = append([]inputEvent{ev}, d.pending...)

		return errNoInputEvent
	}

	uidx := LoadU16(&q.Used.Idx)
	q.Used.Ring[uidx%queueSize].ID = uint32(head)
	q.Used.Ring[uidx%queueSize].Len = usedLen
	StoreAddU16(&q.Used.Idx, 1)
	d.LastAvailIdx[inputEventQueue]++

	return nil
}

func (d *InputDevice) writeEvent(q *SplitQueue, head uint16, ev inputEvent) (uint32, bool) {
	descID := head
	queueSize := q.Size
	var visited [QueueSize]bool
	// Each kept segment holds at least one byte of the event.
	var writable [inputEventLen][]byte
	segments, remaining := 0, inputEventLen

	// Snapshot the complete chain before modifying guest memory. An invalid
	// tail must not publish a partial event or reuse a cyclic writable buffer.
	for {
		if descID >= queueSize || visited[descID] {
			return 0, false
		}
		visited[descID] = true
		desc := q.Desc[descID]
		if desc.Flags & ^uint16(descFNext|descFWrite) != 0 ||
			!guestmem.ValidRange(d.Mem, desc.Addr, uint64(desc.Len)) {
			return 0, false
		}
		if desc.Flags&descFWrite != 0 {
			n := min(uint64(desc.Len), uint64(remaining))
			if n > 0 {
				writable[segments] = d.Mem[desc.Addr : desc.Addr+n]
				segments++
				remaining -= int(n) // n is bounded by the eight-byte event.
			}
		}

		if desc.Flags&descFNext == 0 {
			break
		}

		descID = desc.Next
	}

	if remaining != 0 {
		return 0, false
	}

	var raw [inputEventLen]byte
	binary.LittleEndian.PutUint16(raw[0:], ev.typ)
	binary.LittleEndian.PutUint16(raw[2:], ev.code)
	binary.LittleEndian.PutUint32(raw[4:], uint32(ev.value))
	written := 0
	for _, segment := range writable[:segments] {
		written += copy(segment, raw[written:])
	}

	return inputEventLen, true
}

func (d *InputDevice) drainStatusQueue() error {
	d.mu.Lock()
	err := d.drainStatusQueueLocked()
	d.mu.Unlock()
	if err != nil {
		return err
	}

	return d.Interrupt(inputStatusQueue)
}

func (d *InputDevice) drainStatusQueueLocked() error {
	q := d.VirtQueue[inputStatusQueue]
	if q == nil {
		return ErrVQNotInit
	}

	queueSize := q.Size
	available := LoadU16(&q.Avail.Idx) - d.LastAvailIdx[inputStatusQueue]
	if available == 0 || available > queueSize {
		return errNoInputEvent
	}

	// Process only this bounded publication, even if the guest keeps adding
	// entries while the device mutex is held.
	for range available {
		head := q.Avail.Ring[d.LastAvailIdx[inputStatusQueue]%queueSize]
		uidx := LoadU16(&q.Used.Idx)
		q.Used.Ring[uidx%queueSize].ID = uint32(head)
		q.Used.Ring[uidx%queueSize].Len = 0
		StoreAddU16(&q.Used.Idx, 1)
		d.LastAvailIdx[inputStatusQueue]++
	}

	return nil
}

func (d *InputDevice) configImage() [inputConfigLen]byte {
	d.mu.Lock()
	defer d.mu.Unlock()

	var cfg [inputConfigLen]byte
	cfg[0] = d.configSelect
	cfg[1] = d.configSubsel

	switch d.configSelect {
	case inputCfgIDName:
		cfg[2] = byte(copy(cfg[inputUnionOff:], d.name))
	case inputCfgIDSerial:
		cfg[2] = byte(copy(cfg[inputUnionOff:], "0"))
	case inputCfgIDDevids:
		cfg[2] = 8
		binary.LittleEndian.PutUint16(cfg[inputUnionOff:], busVirtual)
		binary.LittleEndian.PutUint16(cfg[inputUnionOff+2:], 0x1af4)
		switch d.kind {
		case inputKindKeyboard:
			binary.LittleEndian.PutUint16(cfg[inputUnionOff+4:], 0x0001)
		case inputKindTablet:
			binary.LittleEndian.PutUint16(cfg[inputUnionOff+4:], 0x0003)
		}
		binary.LittleEndian.PutUint16(cfg[inputUnionOff+6:], 1)
	case inputCfgPropBits:
		// These pointers do not require touchscreen or touchpad properties.
	case inputCfgEvBits:
		bitmap := d.evBitmap(d.configSubsel)
		cfg[2] = inputBitmapSize(bitmap[:])
		copy(cfg[inputUnionOff:], bitmap[:])
	case inputCfgAbsInfo:
		if d.kind == inputKindTablet && (d.configSubsel == absX || d.configSubsel == absY) {
			cfg[2] = 20 // struct virtio_input_absinfo: min, max, fuzz, flat, resolution.
			binary.LittleEndian.PutUint32(cfg[inputUnionOff+4:], inputAbsMax)
		}
	case inputCfgUnset:
	default:
	}

	return cfg
}

func (d *InputDevice) evBitmap(subsel uint8) [128]byte {
	var bitmap [128]byte

	switch d.kind {
	case inputKindKeyboard:
		switch subsel {
		case evKey:
			for _, code := range supportedKeyboardKeys() {
				setInputBit(bitmap[:], int(code))
			}
		case evRep:
			setInputBit(bitmap[:], 0)
		}
	case inputKindTablet:
		switch subsel {
		case evKey:
			setInputBit(bitmap[:], btnLeft)
			setInputBit(bitmap[:], btnRight)
			setInputBit(bitmap[:], btnMiddle)
		case evRel:
			setInputBit(bitmap[:], relWheel)
		case evAbs:
			setInputBit(bitmap[:], absX)
			setInputBit(bitmap[:], absY)
		}
	}

	return bitmap
}

// NewInputKeyboard creates a keyboard using borrowed guest memory. It ignores
// pointer events and leaves worker startup and shutdown to the caller.
func NewInputKeyboard(irq uint8, inject func() error, mem []byte) *InputDevice {
	return newInputDevice("devbox-kvm keyboard", inputKindKeyboard, irq, InputKeyboardMMIOBase, inject, mem)
}

// NewInputTablet creates an absolute pointer with buttons and wheel scrolling
// using borrowed guest memory. It ignores key events and leaves worker startup
// and shutdown to the caller. Use PointerEventInBounds for current display sizes;
// PointerEvent assumes a 1024x768 framebuffer.
func NewInputTablet(irq uint8, inject func() error, mem []byte) *InputDevice {
	return newInputDevice("devbox-kvm tablet", inputKindTablet, irq, InputPointerMMIOBase, inject, mem)
}

func newInputDevice(
	name string,
	kind inputKind,
	irq uint8,
	mmioBase uint32,
	inject func() error,
	mem []byte,
) *InputDevice {
	d := &InputDevice{
		name:     name,
		kind:     kind,
		irq:      irq,
		mmioBase: mmioBase,
		kick:     make(chan int, QueueSize),
		done:     make(chan struct{}),
	}

	d.ModernTransport = NewModernTransport(d, mem, inject)

	return d
}

// InputPair sends remote keyboard events to one virtio-input device and pointer
// events to another. It does not own either device's lifecycle.
type InputPair struct {
	keyboard *InputDevice
	pointer  *InputDevice
}

// NewInputPair combines a keyboard and absolute tablet for DisplayInput.
// A nil device disables that event stream without affecting the other.
func NewInputPair(keyboard, pointer *InputDevice) *InputPair {
	return &InputPair{keyboard: keyboard, pointer: pointer}
}

// KeyEvent forwards to the keyboard, if both the pair and keyboard are non-nil.
func (p *InputPair) KeyEvent(down bool, keysym uint32) {
	if p != nil && p.keyboard != nil {
		p.keyboard.KeyEvent(down, keysym)
	}
}

// PointerEvent forwards pointer input using the default 1024x768 framebuffer.
// A nil pair or pointer device ignores the event.
func (p *InputPair) PointerEvent(buttonMask uint8, x, y uint16) {
	if p != nil && p.pointer != nil {
		p.pointer.PointerEvent(buttonMask, x, y)
	}
}

// PointerEventInBounds preserves the framebuffer dimensions for absolute input.
// A nil pair or pointer device ignores the event.
func (p *InputPair) PointerEventInBounds(buttonMask uint8, x, y uint16, width, height int) {
	if p != nil && p.pointer != nil {
		p.pointer.PointerEventInBounds(buttonMask, x, y, width, height)
	}
}

func inputBitmapSize(bitmap []byte) byte {
	for i := len(bitmap) - 1; i >= 0; i-- {
		if bitmap[i] != 0 {
			return byte(i + 1)
		}
	}

	return 0
}

func setInputBit(bitmap []byte, bit int) {
	if bit < 0 || bit/8 >= len(bitmap) {
		return
	}

	bitmap[bit/8] |= 1 << (uint(bit) % 8)
}

func inputBitSet(bitmap []byte, bit int) bool {
	if bit < 0 || bit/8 >= len(bitmap) {
		return false
	}

	return bitmap[bit/8]&(1<<(uint(bit)%8)) != 0
}

func synEvent() inputEvent {
	return inputEvent{typ: evSyn, code: synReport}
}

func buttonEvents(oldMask, newMask uint8) []inputEvent {
	buttons := []struct {
		mask uint8
		code uint16
	}{
		{mask: 1 << 0, code: btnLeft},
		{mask: 1 << 1, code: btnMiddle},
		{mask: 1 << 2, code: btnRight},
	}

	events := make([]inputEvent, 0, len(buttons))
	for _, button := range buttons {
		if oldMask&button.mask == newMask&button.mask {
			continue
		}

		value := int32(0)
		if newMask&button.mask != 0 {
			value = 1
		}
		events = append(events, inputEvent{typ: evKey, code: button.code, value: value})
	}

	return events
}

func wheelEvents(oldMask, newMask uint8) []inputEvent {
	var events []inputEvent

	if oldMask&0x08 == 0 && newMask&0x08 != 0 {
		events = append(events, inputEvent{typ: evRel, code: relWheel, value: 1})
	}

	if oldMask&0x10 == 0 && newMask&0x10 != 0 {
		events = append(events, inputEvent{typ: evRel, code: relWheel, value: -1})
	}

	return events
}

func inputKeyCode(keysym uint32) (uint16, bool) {
	if keysym >= 'A' && keysym <= 'Z' {
		keysym += 'a' - 'A'
	}

	if keysym >= 0xffbe && keysym <= 0xffc9 {
		return inputFunctionKey(int(keysym - 0xffbe)), true
	}

	code, ok := map[uint32]uint16{
		keysyms.PrintScreen: keySysRq,
		keysyms.Menu:        keyCompose,
		keysyms.ISOExtra:    key102nd,

		0xff08: keyBackspace,
		0xff09: keyTab,
		0xff0d: keyEnter,
		0xff1b: keyEsc,
		0xffff: keyDelete,
		0xff50: keyHome,
		0xff51: keyLeft,
		0xff52: keyUp,
		0xff53: keyRight,
		0xff54: keyDown,
		0xff55: keyPageUp,
		0xff56: keyPageDown,
		0xff57: keyEnd,
		0xff63: keyInsert,
		0xffe1: keyLeftShift,
		0xffe2: keyRightShift,
		0xffe3: keyLeftCtrl,
		0xffe4: keyRightCtrl,
		0xffe9: keyLeftAlt,
		0xffea: keyRightAlt,
		0xffeb: keyLeftMeta,
		0xffec: keyRightMeta,
		0xffe5: keyCapsLock,
		0xff14: keyScrollLock,
		0xff7f: keyNumLock,
		0xff8d: keyKPEnter,
		0xffaa: keyKPMultiply,
		0xffab: keyKPPlus,
		0xffad: keyKPMinus,
		0xffae: keyKPDot,
		0xffaf: keyKPSlash,
		0xffb0: keyKP0,
		0xffb1: keyKP1,
		0xffb2: keyKP2,
		0xffb3: keyKP3,
		0xffb4: keyKP4,
		0xffb5: keyKP5,
		0xffb6: keyKP6,
		0xffb7: keyKP7,
		0xffb8: keyKP8,
		0xffb9: keyKP9,
		'a':    keyA,
		'b':    keyB,
		'c':    keyC,
		'd':    keyD,
		'e':    keyE,
		'f':    keyF,
		'g':    keyG,
		'h':    keyH,
		'i':    keyI,
		'j':    keyJ,
		'k':    keyK,
		'l':    keyL,
		'm':    keyM,
		'n':    keyN,
		'o':    keyO,
		'p':    keyP,
		'q':    keyQ,
		'r':    keyR,
		's':    keyS,
		't':    keyT,
		'u':    keyU,
		'v':    keyV,
		'w':    keyW,
		'x':    keyX,
		'y':    keyY,
		'z':    keyZ,
		'1':    key1,
		'2':    key2,
		'3':    key3,
		'4':    key4,
		'5':    key5,
		'6':    key6,
		'7':    key7,
		'8':    key8,
		'9':    key9,
		'0':    key0,
		' ':    keySpace,
		'-':    keyMinus,
		'=':    keyEqual,
		'[':    keyLeftBrace,
		']':    keyRightBrace,
		'\\':   keyBackslash,
		';':    keySemicolon,
		'\'':   keyApostrophe,
		'`':    keyGrave,
		',':    keyComma,
		'.':    keyDot,
		'/':    keySlash,
		// Remote displays send modifier transitions separately. Shifted keysyms
		// still identify the same physical key on the US keyboard.
		'!': key1,
		'@': key2,
		'#': key3,
		'$': key4,
		'%': key5,
		'^': key6,
		'&': key7,
		'*': key8,
		'(': key9,
		')': key0,
		'_': keyMinus,
		'+': keyEqual,
		'{': keyLeftBrace,
		'}': keyRightBrace,
		'|': keyBackslash,
		':': keySemicolon,
		'"': keyApostrophe,
		'~': keyGrave,
		'<': keyComma,
		'>': keyDot,
		'?': keySlash,
	}[keysym]

	return code, ok
}

func inputFunctionKey(n int) uint16 {
	return []uint16{
		keyF1, keyF2, keyF3, keyF4, keyF5, keyF6,
		keyF7, keyF8, keyF9, keyF10, keyF11, keyF12,
	}[n]
}

func supportedKeyboardKeys() []uint16 {
	return []uint16{
		keyEsc, key1, key2, key3, key4, key5, key6, key7, key8, key9, key0,
		keyMinus, keyEqual, keyBackspace, keyTab,
		keyQ, keyW, keyE, keyR, keyT, keyY, keyU, keyI, keyO, keyP,
		keyLeftBrace, keyRightBrace, keyEnter, keyLeftCtrl,
		keyA, keyS, keyD, keyF, keyG, keyH, keyJ, keyK, keyL,
		keySemicolon, keyApostrophe, keyGrave, keyLeftShift, keyBackslash,
		keyZ, keyX, keyC, keyV, keyB, keyN, keyM, keyComma, keyDot,
		keySlash, keyRightShift, keyLeftAlt, keySpace, keyCapsLock,
		keyF1, keyF2, keyF3, keyF4, keyF5, keyF6, keyF7, keyF8, keyF9,
		keyF10, keyNumLock, keyScrollLock, keyF11, keyF12, keyHome, keyUp,
		keyPageUp, keyLeft, keyRight, keyEnd, keyDown, keyPageDown,
		keyInsert, keyDelete, keyRightCtrl, keyRightAlt, keyLeftMeta, keyRightMeta,
		key102nd, keySysRq, keyCompose,
		keyKP0, keyKP1, keyKP2, keyKP3, keyKP4, keyKP5, keyKP6, keyKP7, keyKP8, keyKP9,
		keyKPEnter, keyKPMultiply, keyKPPlus, keyKPMinus, keyKPDot, keyKPSlash,
	}
}
