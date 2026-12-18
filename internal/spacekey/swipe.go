package spacekey

/*
#cgo LDFLAGS: -framework ApplicationServices -framework CoreFoundation
#include <ApplicationServices/ApplicationServices.h>
#include <mach/mach_time.h>
#include <string.h>
#include <unistd.h>

// spacekey_post_key posts keycode down and up with exactly flags from the
// HID system state source to the HID tap, 10 ms apart, then waits 10 ms.
// Returns 0, -1 when no event source, -2 when an event could not be made.
static int spacekey_post_key(CGKeyCode keycode, CGEventFlags flags) {
	CGEventSourceRef src = CGEventSourceCreate(kCGEventSourceStateHIDSystemState);
	if (!src) return -1;
	int rc = 0;
	for (int down = 1; down >= 0 && rc == 0; down--) {
		CGEventRef e = CGEventCreateKeyboardEvent(src, keycode, down);
		if (!e) {
			rc = -2;
			break;
		}
		CGEventSetFlags(e, flags);
		CGEventPost(kCGHIDEventTap, e);
		CFRelease(e);
		usleep(10000);
	}
	CFRelease(src);
	return rc;
}

// The synthetic Dock swipe, ported from InstantSpaceSwitcher main 2b883a9
// (Sources/ISS/ISS.c: iss_post_modern_dock_swipe, iss_perform_switch_gesture,
// iss_modern_swipe_sign; Sources/ISS/event_serialize.c:
// iss_generate_iohid_payload, iss_augment_dock_swipe_event), its macOS 27
// form: a DockControl gesture event carrying a serialized IOHID fluid-touch
// payload in field 4205, each posted with a companion gesture event.

static const CGEventField skTypeField = (CGEventField)55;
static const CGEventField skGestureHIDType = (CGEventField)110;
static const CGEventField skSwipeMask = (CGEventField)115;
static const CGEventField skSwipeMotion = (CGEventField)123;
static const CGEventField skSwipeProgress = (CGEventField)124;
static const CGEventField skSwipePositionX = (CGEventField)125;
static const CGEventField skSwipePositionY = (CGEventField)126;
static const CGEventField skSwipeVelocityX = (CGEventField)129;
static const CGEventField skSwipeVelocityY = (CGEventField)130;
static const CGEventField skGesturePhase = (CGEventField)132;
static const CGEventField skGesturePhaseAlias = (CGEventField)134;
static const CGEventField skZoomDeltaY = (CGEventField)138;
static const CGEventField skSourcePIDAlias = (CGEventField)169;
enum { skEventGesture = 29, skEventDockControl = 30 };
enum { skPhaseBegan = 1, skPhaseChanged = 2, skPhaseEnded = 4 };
static const uint32_t skHIDDockSwipe = 23;
static const int64_t skMotionHorizontal = 1;
static const double skFlingVelocity = 9999.0; // the Ended fling on macOS 27

#pragma pack(push, 1)
typedef struct { uint32_t size, type, options; uint8_t depth; uint8_t reserved[3]; } skHIDBase;
typedef struct {
	skHIDBase base;
	int32_t position_x, position_y, position_z;
	uint32_t swipe_mask;
	uint16_t gesture_motion, gesture_flavor;
	int32_t swipe_progress;
} skHIDFluid;
typedef struct { skHIDBase base; int32_t velocity_x, velocity_y, velocity_z; } skHIDVelocity;
typedef struct { uint64_t timestamp, sender_id; uint32_t options, attribute_length, event_count; } skHIDHeader;
#pragma pack(pop)
_Static_assert(sizeof(skHIDBase) == 16, "base");
_Static_assert(sizeof(skHIDFluid) == 40, "fluid");
_Static_assert(sizeof(skHIDVelocity) == 28, "velocity");
_Static_assert(sizeof(skHIDHeader) == 28, "header");
static const uint32_t skHIDVelocityType = 9;
static const uint32_t skHIDFluidType = 23;
static const uint16_t skFlavorDockPrimary = 3;

static int32_t sk_fixed(double v) {
	int32_t f = (int32_t)(v * 65536.0);
	if (f == 0 && v != 0.0) return v > 0.0 ? 1 : -1;
	return f;
}

// sk_payload writes ev's IOHID payload into p, which holds at least 96
// bytes, and returns its length.
static size_t sk_payload(CGEventRef ev, uint8_t *p) {
	int64_t phase = CGEventGetIntegerValueField(ev, skGesturePhase);
	double vx = CGEventGetDoubleValueField(ev, skSwipeVelocityX);
	double vy = CGEventGetDoubleValueField(ev, skSwipeVelocityY);
	int velocity = vx != 0.0 || vy != 0.0 || phase == skPhaseEnded;
	size_t len = sizeof(skHIDHeader) + sizeof(skHIDFluid) + (velocity ? sizeof(skHIDVelocity) : 0);
	memset(p, 0, len);
	skHIDHeader *h = (skHIDHeader *)p;
	uint64_t ts = CGEventGetTimestamp(ev);
	h->timestamp = ts ? ts : mach_absolute_time();
	h->event_count = velocity ? 2 : 1;
	skHIDFluid *f = (skHIDFluid *)(p + sizeof *h);
	f->base.size = sizeof *f;
	f->base.type = skHIDFluidType;
	f->base.options = (uint32_t)((phase & 0xFF) << 24);
	f->position_x = sk_fixed(CGEventGetDoubleValueField(ev, skSwipePositionX));
	f->position_y = sk_fixed(CGEventGetDoubleValueField(ev, skSwipePositionY));
	f->swipe_mask = (uint32_t)CGEventGetIntegerValueField(ev, skSwipeMask);
	f->gesture_motion = (uint16_t)CGEventGetIntegerValueField(ev, skSwipeMotion);
	f->gesture_flavor = skFlavorDockPrimary;
	f->swipe_progress = sk_fixed(CGEventGetDoubleValueField(ev, skSwipeProgress));
	if (velocity) {
		skHIDVelocity *v = (skHIDVelocity *)(p + sizeof *h + sizeof *f);
		v->base.size = sizeof *v;
		v->base.type = skHIDVelocityType;
		v->base.depth = 1;
		v->velocity_x = sk_fixed(vx);
		v->velocity_y = sk_fixed(vy);
	}
	return len;
}

// sk_augment is ev serialized with its IOHID payload appended as field 4205
// (a 2-byte big-endian length, then the 2-byte big-endian field), and read
// back. Returns a retained event, or NULL when the serialization is not
// version 2 or an event could not be made.
static CGEventRef sk_augment(CGEventRef ev) {
	CFDataRef data = CGEventCreateData(kCFAllocatorDefault, ev);
	if (!data) return NULL;
	const uint8_t *b = CFDataGetBytePtr(data);
	CFIndex n = CFDataGetLength(data);
	if (n < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 || b[3] != 2) {
		CFRelease(data);
		return NULL;
	}
	uint8_t payload[sizeof(skHIDHeader) + sizeof(skHIDFluid) + sizeof(skHIDVelocity)];
	size_t len = sk_payload(ev, payload);
	CFMutableDataRef out = CFDataCreateMutableCopy(kCFAllocatorDefault, 0, data);
	CFRelease(data);
	if (!out) return NULL;
	uint8_t tag[4] = { (uint8_t)(len >> 8), (uint8_t)len, (uint8_t)(4205 >> 8), (uint8_t)(4205 & 0xFF) };
	CFDataAppendBytes(out, tag, 4);
	CFDataAppendBytes(out, payload, (CFIndex)len);
	CGEventRef aug = CGEventCreateFromData(kCFAllocatorDefault, out);
	CFRelease(out);
	return aug;
}

// sk_swipe_sign: right is negative on macOS 27, read through natural
// scrolling.
static double sk_swipe_sign(int right) {
	Boolean valid = false;
	Boolean natural = CFPreferencesGetAppBooleanValue(CFSTR("com.apple.swipescrolldirection"), kCFPreferencesAnyApplication, &valid);
	double s = right ? -1.0 : 1.0;
	return (!valid || natural) ? s : -s;
}

// sk_post_phase posts one phase of the swipe. Returns 0, -1 when an event
// could not be made, -2 when the serialization is not version 2.
static int sk_post_phase(int64_t phase, double sign) {
	CGEventRef ev = CGEventCreate(NULL);
	if (!ev) return -1;
	CGEventSetIntegerValueField(ev, skTypeField, skEventDockControl);
	CGEventSetIntegerValueField(ev, skGestureHIDType, skHIDDockSwipe);
	CGEventSetIntegerValueField(ev, skGesturePhase, phase);
	CGEventSetIntegerValueField(ev, skSwipeMotion, skMotionHorizontal);
	CGEventSetDoubleValueField(ev, skSwipeProgress, sign * 0.000016);
	CGEventSetIntegerValueField(ev, skGesturePhaseAlias, phase);
	CGEventSetDoubleValueField(ev, skZoomDeltaY, 3.0);
	CGEventSetDoubleValueField(ev, skSourcePIDAlias, (double)mach_absolute_time());
	CGEventSetDoubleValueField(ev, skSwipePositionX, 0.1);
	if (phase == skPhaseEnded) CGEventSetDoubleValueField(ev, skSwipeVelocityX, sign * skFlingVelocity);
	CGEventRef aug = sk_augment(ev);
	CFRelease(ev);
	if (!aug) return -2;
	CGEventRef companion = CGEventCreate(NULL); // the Dock ignores a DockControl event without one
	if (!companion) {
		CFRelease(aug);
		return -1;
	}
	CGEventSetIntegerValueField(companion, skTypeField, skEventGesture);
	CGEventPost(kCGSessionEventTap, aug);
	CGEventPost(kCGSessionEventTap, companion);
	CFRelease(aug);
	CFRelease(companion);
	return 0;
}

// spacekey_swipe posts Began, Changed and Ended back to back. Returns
// sk_post_phase's first failure, or 0.
static int spacekey_swipe(int right) {
	double sign = sk_swipe_sign(right);
	int64_t phases[] = { skPhaseBegan, skPhaseChanged, skPhaseEnded };
	for (int i = 0; i < 3; i++) {
		int rc = sk_post_phase(phases[i], sign);
		if (rc != 0) return rc;
	}
	return 0;
}
*/
import "C"

import (
	"fmt"

	"github.com/cehbz/spacekit/internal/skylight"
)

// Desktop posts the Desktop n shortcut (symbolic hotkey 117+n) with the
// keycode and modifiers System Settings holds for it. It switches the
// display holding desktop n, wherever the pointer is. A disabled shortcut
// is an error, and nothing is posted.
func Desktop(n int) error {
	key, flags, enabled, err := skylight.SymbolicHotKey(117 + n)
	if err != nil {
		return fmt.Errorf("reading the Desktop %d shortcut: %w", n, err)
	}
	if !enabled {
		return fmt.Errorf("the Desktop %d shortcut is disabled: enable it in System Settings, Keyboard, Keyboard Shortcuts, Mission Control", n)
	}
	if rc := C.spacekey_post_key(C.CGKeyCode(key), C.CGEventFlags(flags)); rc != 0 {
		return fmt.Errorf("posting the Desktop %d shortcut failed (rc=%d)", n, int(rc))
	}
	return nil
}

// SwipeOn posts the synthetic Dock swipe on the display whose UUID is
// display (on), stepping it one space right or left with no animation. The
// Dock ignores it while a window is held or a mouse button is down. A
// display already at that end of its spaces is an error and nothing is
// posted, since a swipe past the end leaves the Dock on a black screen on
// macOS 27.
func SwipeOn(display string, right bool) error {
	displays, err := skylight.ManagedDisplaySpaces()
	if err != nil {
		return err
	}
	for _, d := range displays {
		if d.UUID != display {
			continue
		}
		i := -1
		for j, sp := range d.Spaces {
			if sp.ID() == d.CurrentSpace.ID() {
				i = j
			}
		}
		if i < 0 || (right && i+1 >= len(d.Spaces)) || (!right && i == 0) {
			return fmt.Errorf("display %s shows space %d, at the end of its spaces or not among them: not swiping", display, d.CurrentSpace.ID())
		}
		return on(display, func() error {
			if rc := C.spacekey_swipe(boolInt(right)); rc != 0 {
				return fmt.Errorf("posting the Dock swipe failed (rc=%d)", int(rc))
			}
			return nil
		})
	}
	return fmt.Errorf("no display %s", display)
}

func boolInt(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
