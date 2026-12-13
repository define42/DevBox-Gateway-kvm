package virtio

import "testing"

func TestInputKeyboardKeypad(t *testing.T) {
	t.Parallel()
	dev := NewInputKeyboard(5, nil, nil)
	cfg := readInputConfig(dev, inputCfgEvBits, evKey)
	for keysym, code := range map[uint32]uint16{
		0xffb0: 82, 0xffb1: 79, 0xffb2: 80, 0xffb3: 81, 0xffb4: 75,
		0xffb5: 76, 0xffb6: 77, 0xffb7: 71, 0xffb8: 72, 0xffb9: 73,
		0xff8d: 96, 0xffaa: 55, 0xffab: 78, 0xffad: 74, 0xffae: 83, 0xffaf: 98,
	} {
		if !inputBitSet(cfg[inputUnionOff:], int(code)) {
			t.Errorf("keyboard does not advertise evdev code %d", code)
		}
		if got, ok := inputKeyCode(keysym); !ok || got != code {
			t.Errorf("keysym %#x produced (%d, %t), want (%d, true)", keysym, got, ok, code)
		}
	}
}
