//go:build darwin

package hostpower

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <stdlib.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/ps/IOPowerSources.h>

// IOPMCopyActivePMPreferences is what `pmset -g` prints its settings in use
// from: the preferences of each power source, keyed by the source's name. No
// public header declares it.
extern CFDictionaryRef IOPMCopyActivePMPreferences(void);

// hostpower_energy_mode puts the energy mode of the providing power source in
// *value and answers 1, or 0 when the machine has no energy mode. It answers
// -1 when the preferences could not be copied, -2 when the power sources could
// not, -3 when the preferences name none for the providing source and -4 when
// the mode is not a number.
static int hostpower_energy_mode(int *value) {
	CFDictionaryRef prefs = IOPMCopyActivePMPreferences();
	if (prefs == NULL) {
		return -1;
	}
	CFTypeRef info = IOPSCopyPowerSourcesInfo();
	if (info == NULL) {
		CFRelease(prefs);
		return -2;
	}
	int answer = -3;
	CFStringRef source = IOPSGetProvidingPowerSourceType(info);
	CFTypeRef settings = source == NULL ? NULL : CFDictionaryGetValue(prefs, source);
	if (settings != NULL && CFGetTypeID(settings) == CFDictionaryGetTypeID()) {
		CFTypeRef mode = CFDictionaryGetValue((CFDictionaryRef)settings, CFSTR("LowPowerMode"));
		if (mode == NULL) {
			answer = 0;
		} else if (CFGetTypeID(mode) == CFNumberGetTypeID() && CFNumberGetValue((CFNumberRef)mode, kCFNumberIntType, value)) {
			answer = 1;
		} else {
			answer = -4;
		}
	}
	CFRelease(info);
	CFRelease(prefs);
	return answer;
}

// hostpower_root_domain answers 1 when the root domain's boolean property NAME
// is true, 0 when it is false, -3 when it has none, -1 when there is no root
// domain and -2 when the property is not a boolean.
static int hostpower_root_domain(const char *name) {
	io_service_t root = IOServiceGetMatchingService(kIOMainPortDefault, IOServiceMatching("IOPMrootDomain"));
	if (root == IO_OBJECT_NULL) {
		return -1;
	}
	CFStringRef key = CFStringCreateWithCString(kCFAllocatorDefault, name, kCFStringEncodingUTF8);
	CFTypeRef v = IORegistryEntryCreateCFProperty(root, key, kCFAllocatorDefault, 0);
	CFRelease(key);
	IOObjectRelease(root);
	if (v == NULL) {
		return -3;
	}
	int answer = -2;
	if (CFGetTypeID(v) == CFBooleanGetTypeID()) {
		answer = CFBooleanGetValue((CFBooleanRef)v) ? 1 : 0;
	}
	CFRelease(v);
	return answer;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// EnergyMode reads the energy mode the host runs in, `pmset -g`'s powermode
// verbatim (EnergyModeLowPower, EnergyModeHighPower); empty when the machine
// has none.
func (*Host) EnergyMode() (string, error) {
	return readEnergyMode(activeEnergyMode)
}

// LidClosedAwake answers whether the lid is closed while system sleep is
// disabled: persistent wifi mode's closed lid, which the CPU governor gives
// the machine's whole power to.
func (*Host) LidClosedAwake() (bool, error) {
	return readLidClosedAwake(func(name string) (bool, error) {
		value, _, err := RootDomainBool(name)
		return value, err
	})
}

// activeEnergyMode reads the energy mode in the active preferences of the
// providing power source.
func activeEnergyMode() (int, bool, error) {
	var value C.int
	switch answer := C.hostpower_energy_mode(&value); answer {
	case 1:
		return int(value), true, nil
	case 0:
		return 0, false, nil
	case -1:
		return 0, false, fmt.Errorf("hostpower: IOPMCopyActivePMPreferences answered nothing")
	case -2:
		return 0, false, fmt.Errorf("hostpower: IOPSCopyPowerSourcesInfo answered nothing")
	case -3:
		return 0, false, fmt.Errorf("hostpower: IOPMCopyActivePMPreferences holds no settings for the providing power source")
	default:
		return 0, false, fmt.Errorf("hostpower: IOPMCopyActivePMPreferences' LowPowerMode is not a number (%d)", int(answer))
	}
}

// RootDomainBool reads the boolean property name of the power management root
// domain (IOPMrootDomain); present is false when the machine's has none.
func RootDomainBool(name string) (value, present bool, err error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	switch answer := C.hostpower_root_domain(cname); answer {
	case 0:
		return false, true, nil
	case 1:
		return true, true, nil
	case -3:
		return false, false, nil
	case -1:
		return false, false, fmt.Errorf("hostpower: read %s: IOPMrootDomain was not found", name)
	default:
		return false, false, fmt.Errorf("hostpower: IOPMrootDomain's %s is not a boolean (%d)", name, int(answer))
	}
}
