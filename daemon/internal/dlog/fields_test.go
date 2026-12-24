package dlog

import (
	"errors"
	"reflect"
	"testing"
)

func TestMergeOverlaysExtraOnACopyOfBase(t *testing.T) {
	tests := []struct {
		name  string
		base  Context
		extra Context
		want  Context
	}{
		{name: "disjoint keys are both kept", base: Context{"a": 1}, extra: Context{"b": 2}, want: Context{"a": 1, "b": 2}},
		{name: "a shared key takes extra's value", base: Context{"a": 1}, extra: Context{"a": 2}, want: Context{"a": 2}},
		{name: "a nil base is no fields", extra: Context{"b": 2}, want: Context{"b": 2}},
		{name: "a nil extra is no change", base: Context{"a": 1}, want: Context{"a": 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := Merge(tt.base, tt.extra)

			// Assert.
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Merge = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMergeNeverWritesThroughToItsArguments(t *testing.T) {
	// Arrange.
	base, extra := Context{"a": 1}, Context{"b": 2}

	// Act.
	got := Merge(base, extra)
	got["c"] = 3

	// Assert.
	if !reflect.DeepEqual(base, Context{"a": 1}) || !reflect.DeepEqual(extra, Context{"b": 2}) {
		t.Fatalf("base = %v, extra = %v; want both untouched", base, extra)
	}
}

func TestWithCauseStampsTheErrorOnACopy(t *testing.T) {
	// Arrange.
	fields := Context{KeyWorkspaceID: "ws-1"}

	// Act.
	got := WithCause(fields, errors.New("the store is gone"))

	// Assert.
	if !reflect.DeepEqual(got, Context{KeyWorkspaceID: "ws-1", "cause": "the store is gone"}) {
		t.Fatalf("WithCause = %v, want the fields and the cause", got)
	}
	if _, stamped := fields["cause"]; stamped {
		t.Fatalf("fields = %v, want the caller's map untouched", fields)
	}
}

func TestAsTransientMarksACopy(t *testing.T) {
	tests := []struct {
		name   string
		fields Context
		want   Context
	}{
		{name: "fields are kept beside the mark", fields: Context{"kind": "unreachable"}, want: Context{"kind": "unreachable", TransientKey: true}},
		{name: "nil fields are the mark alone", want: Context{TransientKey: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := AsTransient(tt.fields)

			// Assert.
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("AsTransient = %v, want %v", got, tt.want)
			}
			if _, written := tt.fields[TransientKey]; written {
				t.Fatalf("AsTransient wrote through to its argument: %v", tt.fields)
			}
		})
	}
}

func TestStampKeepsTheRecordWithItsBoundWorkspace(t *testing.T) {
	tests := []struct {
		name      string
		bound     Context
		call      Context
		wantID    any
		wantNamed any
	}{
		{"unbound takes the call's", nil, Context{KeyWorkspaceID: "called"}, "called", nil},
		{"bound and unnamed stays bound", Context{KeyWorkspaceID: "bound"}, Context{"k": 1}, "bound", nil},
		{"the same workspace is named once", Context{KeyWorkspaceID: "bound"}, Context{KeyWorkspaceID: "bound"}, "bound", nil},
		{"an empty name leaves the bound one", Context{KeyWorkspaceID: "bound"}, Context{KeyWorkspaceID: ""}, "", nil},
		{"another workspace is named beside it", Context{KeyWorkspaceID: "bound"}, Context{KeyWorkspaceID: "other"}, "bound", "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange, Act.
			got := stamp(tt.bound, tt.call)

			// Assert.
			if got[KeyWorkspaceID] != tt.wantID || got[KeyNamedWorkspaceID] != tt.wantNamed {
				t.Fatalf("stamp = %v, want workspace_id %v and named_workspace_id %v", got, tt.wantID, tt.wantNamed)
			}
		})
	}
}

func TestATestLoggerStampsAsTheRealOneDoes(t *testing.T) {
	// Arrange.
	log := NewTestLogger()

	// Act.
	log.With(Context{KeyWorkspaceID: "bound"}).Info("op.test", "named another", Context{KeyWorkspaceID: "other"})

	// Assert.
	got := log.Records()[0].Context
	if got[KeyWorkspaceID] != "bound" || got[KeyNamedWorkspaceID] != "other" {
		t.Fatalf("context = %v, want the bound workspace to keep the record", got)
	}
}
