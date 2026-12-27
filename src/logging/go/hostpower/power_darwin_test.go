//go:build darwin

package hostpower

import "testing"

func TestTheHostReadsItsEnergyModeAndClosedLid(t *testing.T) {
	// Act.
	mode, modeErr := (&Host{}).EnergyMode()
	_, lidErr := (&Host{}).LidClosedAwake()

	// Assert.
	if modeErr != nil || lidErr != nil {
		t.Fatalf("EnergyMode = %q, %v; LidClosedAwake = %v; want both read", mode, modeErr, lidErr)
	}
}

func TestRootDomainBoolTellsAPropertyTheMachineHasNone(t *testing.T) {
	// Act.
	value, present, err := RootDomainBool("ZettelNoSuchProperty")

	// Assert.
	if value || present || err != nil {
		t.Fatalf("RootDomainBool = %v, %v, %v; want absent and no error", value, present, err)
	}
}

func TestTheHostReadsItsPowerSource(t *testing.T) {
	// Act.
	got, err := (&Host{}).Power()

	// Assert.
	if err != nil || (got != PowerAC && got != PowerBattery) {
		t.Fatalf("Power = %v, %v; want AC or battery", got, err)
	}
}
