package hostpower

import (
	"errors"
	"slices"
	"testing"
)

func TestReadEnergyMode(t *testing.T) {
	unread := errors.New("IOPMCopyActivePMPreferences answered nothing")
	cases := []struct {
		name    string
		value   int
		present bool
		err     error
		want    string
	}{
		{name: "High Power Mode", value: 2, present: true, want: EnergyModeHighPower},
		{name: "Low Power Mode", value: 1, present: true, want: EnergyModeLowPower},
		{name: "the automatic mode", value: 0, present: true, want: "0"},
		{name: "a machine with no energy mode", want: ""},
		{name: "a read that fails answers its error", err: unread},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := readEnergyMode(func() (int, bool, error) { return tc.value, tc.present, tc.err })

			// Assert
			if !errors.Is(err, tc.err) || got != tc.want {
				t.Fatalf("readEnergyMode = %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestReadLidClosedAwake(t *testing.T) {
	noLid, noSleep := errors.New("no lid read"), errors.New("no sleep read")
	cases := []struct {
		name             string
		closed, disabled bool
		lidErr, sleepErr error
		want             bool
		wantErr          error
		wantRead         []string
	}{
		{name: "a closed lid with sleep disabled", closed: true, disabled: true, want: true, wantRead: []string{clamshellProperty, sleepDisabledProperty}},
		{name: "a closed lid with sleep enabled", closed: true, wantRead: []string{clamshellProperty, sleepDisabledProperty}},
		{name: "an open lid never reads sleep", disabled: true, sleepErr: noSleep, wantRead: []string{clamshellProperty}},
		{name: "a lid that cannot be read answers its error", lidErr: noLid, wantErr: noLid, wantRead: []string{clamshellProperty}},
		{name: "a sleep setting that cannot be read answers its error", closed: true, sleepErr: noSleep, wantErr: noSleep, wantRead: []string{clamshellProperty, sleepDisabledProperty}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var read []string
			property := func(name string) (bool, error) {
				read = append(read, name)
				if name == clamshellProperty {
					return tc.closed, tc.lidErr
				}
				return tc.disabled, tc.sleepErr
			}

			// Act
			got, err := readLidClosedAwake(property)

			// Assert
			if !errors.Is(err, tc.wantErr) || got != tc.want || !slices.Equal(read, tc.wantRead) {
				t.Fatalf("readLidClosedAwake = %v, %v after reading %v; want %v, %v after %v", got, err, read, tc.want, tc.wantErr, tc.wantRead)
			}
		})
	}
}
