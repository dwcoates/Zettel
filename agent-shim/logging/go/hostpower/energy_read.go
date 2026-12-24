package hostpower

import "strconv"

// The energy mode and persistent Wi-Fi's closed lid are read in process, never
// by running `pmset` or `ioreg` (2026-12-24): at a load average of 80 to 118
// starting a program alone took longer than the reads' 140ms and 250ms bounds,
// and the CPU governor held every test unit back for minutes on reads that had
// not failed. These functions say what the platform's answers mean; the reads
// themselves are energy_darwin.go's.

// The properties of the power management root domain (IOPMrootDomain) that say
// persistent Wi-Fi's closed lid.
const (
	clamshellProperty     = "AppleClamshellState"
	sleepDisabledProperty = "SleepDisabled"
)

// readEnergyMode answers the energy mode MODE reads for the power source in
// use, as `pmset -g` prints it; empty when the machine has none.
func readEnergyMode(mode func() (value int, present bool, err error)) (string, error) {
	value, present, err := mode()
	if err != nil || !present {
		return "", err
	}
	return strconv.Itoa(value), nil
}

// readLidClosedAwake answers whether PROPERTY reads the lid as closed while
// system sleep is disabled: the machine running as persistent wifi mode leaves
// it under a closed lid. A property the machine does not have reads false (a
// machine without a lid, or one whose sleep was never disabled); an open lid
// never reads whether sleep is disabled.
func readLidClosedAwake(property func(name string) (bool, error)) (bool, error) {
	closed, err := property(clamshellProperty)
	if err != nil || !closed {
		return false, err
	}
	return property(sleepDisabledProperty)
}
