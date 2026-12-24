package turnpath_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"zettel/daemon/internal/turnpath"
	"zettel/daemon/internal/turnpath/turnpathtest"
)

// optional is every field a caller may leave unset, by the struct that holds
// it. A field added without a requirement fails
// TestEachMissingRequiredDependencyIsRefusedByName until it is required or
// named here.
var optional = map[string][]string{
	"Deps":        {"MomentaryDwell"},
	"FeedSources": {"SlackSubdomain"},
}

// unset clears FIELD of the struct S points at.
func unset(s any, field string) {
	f := reflect.ValueOf(s).Elem().FieldByName(field)
	f.Set(reflect.Zero(f.Type()))
}

func TestEachMissingRequiredDependencyIsRefusedByName(t *testing.T) {
	structs := []struct {
		of     string
		fields reflect.Type
		// without answers dependencies with FIELD of the struct unset.
		without func(deps *turnpath.Deps, field string)
	}{
		{
			of: "Deps", fields: reflect.TypeFor[turnpath.Deps](),
			without: func(deps *turnpath.Deps, field string) { unset(deps, field) },
		},
		{
			of: "FeedSources", fields: reflect.TypeFor[turnpath.FeedSources](),
			without: func(deps *turnpath.Deps, field string) {
				build := deps.FeedSources
				deps.FeedSources = func(status turnpath.Status) (turnpath.FeedSources, error) {
					sources, err := build(status)
					unset(&sources, field)
					return sources, err
				}
			},
		},
		{
			of: "Observers", fields: reflect.TypeFor[turnpath.Observers](),
			without: func(deps *turnpath.Deps, field string) {
				build := deps.Observers
				deps.Observers = func(views turnpath.Views) (turnpath.Observers, error) {
					observers, err := build(views)
					unset(&observers, field)
					return observers, err
				}
			},
		},
		{
			of: "Sessions", fields: reflect.TypeFor[turnpath.Sessions](),
			without: func(deps *turnpath.Deps, field string) {
				build := deps.Sessions
				deps.Sessions = func(wiring turnpath.SessionWiring) (turnpath.Sessions, error) {
					sessions, err := build(wiring)
					unset(&sessions, field)
					return sessions, err
				}
			},
		},
	}
	complete := turnpathtest.Deps(t)
	for _, s := range structs {
		for i := range s.fields.NumField() {
			field := s.fields.Field(i).Name
			t.Run(s.of+"."+field, func(t *testing.T) {
				// Arrange
				deps := complete
				s.without(&deps, field)
				want := "turnpath: " + s.of + "." + field + " is required"

				// Act
				path, err := turnpath.New(deps)

				// Assert
				if slices.Contains(optional[s.of], field) {
					if err != nil {
						t.Fatalf("New without the optional %s.%s = %v, want it built", s.of, field, err)
					}
					return
				}
				if err == nil || err.Error() != want || path != nil {
					t.Fatalf("New = %v, %v; want no path and %q", path, err, want)
				}
			})
		}
	}
}

func TestEveryMissingDependencyIsNamedAtOnce(t *testing.T) {
	// Arrange
	deps := turnpathtest.Deps(t)
	deps.Judge, deps.Clock = nil, nil

	// Act
	_, err := turnpath.New(deps)

	// Assert
	if want := "turnpath: Deps.Clock, Deps.Judge is required"; err == nil || err.Error() != want {
		t.Fatalf("New = %v, want %q", err, want)
	}
}

func TestABuildersFailureIsAnsweredAsItIs(t *testing.T) {
	refusal := errors.New("the builder refused")
	tests := []struct {
		name string
		fail func(*turnpath.Deps)
	}{
		{name: "FeedSources", fail: func(d *turnpath.Deps) {
			d.FeedSources = func(turnpath.Status) (turnpath.FeedSources, error) { return turnpath.FeedSources{}, refusal }
		}},
		{name: "Observers", fail: func(d *turnpath.Deps) {
			d.Observers = func(turnpath.Views) (turnpath.Observers, error) { return turnpath.Observers{}, refusal }
		}},
		{name: "Sessions", fail: func(d *turnpath.Deps) {
			d.Sessions = func(turnpath.SessionWiring) (turnpath.Sessions, error) { return turnpath.Sessions{}, refusal }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			deps := turnpathtest.Deps(t)
			tt.fail(&deps)

			// Act
			path, err := turnpath.New(deps)

			// Assert: the builder's own error, unwrapped, since the builder
			// already says what it failed to build.
			if err != refusal || path != nil {
				t.Fatalf("New = %v, %v; want no path and the builder's own error", path, err)
			}
		})
	}
}
