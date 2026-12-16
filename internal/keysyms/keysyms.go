// Package keysyms defines key identifiers shared by remote input and guest keyboards.
package keysyms

// X11 keysyms for the PC Print Screen and application menu keys.
const (
	PrintScreen = 0xff61
	Menu        = 0xff67
)

// ISOExtra identifies the physical key between left Shift and Z. Its character
// depends on the guest layout. Use a private value outside the X11 keysym range
// so the key stays distinct from a Unicode '<' or a regular backslash.
const ISOExtra uint32 = 0x80000056
