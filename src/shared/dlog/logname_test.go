package dlog

import "testing"

const testLogID = "0054899b8c24410e"

func TestParseWorkspaceLogName(t *testing.T) {
	former := formerLogPrefix + testLogID
	log := func(runtime string, warnings bool, generation int) WorkspaceLogName {
		return WorkspaceLogName{WorkspaceID: testLogID, Runtime: runtime, Warnings: warnings, Generation: generation}
	}
	replacement := func(runtime string, warnings bool) WorkspaceLogName {
		name := log(runtime, warnings, 0)
		name.Replacement = true
		return name
	}
	cases := []struct {
		name string
		want WorkspaceLogName
	}{
		{"zettel-" + testLogID + "-daemon-1.log.next", replacement("daemon", false)},
		{"zettel-" + testLogID + "-shim-1.warn.log.next", replacement("shim", true)},
		{former + "-webapp-1.log.next", replacement("webapp", false)},
		{"zettel-" + testLogID + "-daemon-4268611927.log", log("daemon", false, 0)},
		{"zettel-" + testLogID + "-shim-1.warn.log", log("shim", true, 0)},
		{"zettel-" + testLogID + "-webapp-1.log.3", log("webapp", false, 3)},
		{"zettel-" + testLogID + "-sidecar-1.warn.log.5", log("sidecar", true, 5)},
		{"zettel-" + testLogID + "-emacs-9A8fUl.log", log("emacs", false, 0)},
		{"zettel-9e138edb-daemon-1.log", WorkspaceLogName{WorkspaceID: "9e138edb", Runtime: "daemon"}},
		{former + "-daemon-4268611927.log", log("daemon", false, 0)},
		{former + "-shim-1.warn.log", log("shim", true, 0)},
		{former + "-webapp-1.log.1", log("webapp", false, 1)},
		{former + "-sidecar-1.warn.log.5", log("sidecar", true, 5)},
		{former + "-emacs-9A8fUl.log", log("emacs", false, 0)},
		{former + "-emacs-9A8fUl.warn.log.2", log("emacs", true, 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got, ok := ParseWorkspaceLogName(tc.name)

			// Assert.
			if !ok || got != tc.want {
				t.Fatalf("ParseWorkspaceLogName(%q) = (%+v, %v), want %+v", tc.name, got, ok, tc.want)
			}
		})
	}
}

func TestParseWorkspaceLogNameRefusesEveryOtherName(t *testing.T) {
	former := formerLogPrefix + testLogID
	cases := []struct{ why, name string }{
		{"a central log", "daemon.run.log"},
		{"an unknown runtime", "zettel-" + testLogID + "-notifier-1.log"},
		{"an id of another width", "zettel-0054899b8c24-daemon-1.log"},
		{"an id that is not hex", "zettel-0054899b8c2441zz-daemon-1.log"},
		{"no unique part", "zettel-" + testLogID + "-daemon.log"},
		{"another ending", "zettel-" + testLogID + "-daemon-1.log.bak"},
		{"the replacement of a generation", "zettel-" + testLogID + "-daemon-1.log.1.next"},
		{"generation zero", "zettel-" + testLogID + "-daemon-1.log.0"},
		{"a generation no int holds", "zettel-" + testLogID + "-daemon-1.log.99999999999999999999"},
		{"something before the name", "x-zettel-" + testLogID + "-daemon-1.log"},
		{"the former prefix alone", formerLogPrefix + "notes.log"},
		{"a former name with an 8-hex id", formerLogPrefix + "9e138edb-daemon-1.log"},
		{"a former daemon name with letters in its unique part", former + "-daemon-1a.log"},
		{"a former name with an unknown runtime", former + "-notifier-1.log"},
		{"a former name with another ending", former + "-daemon-1.txt"},
	}
	for _, tc := range cases {
		t.Run(tc.why, func(t *testing.T) {
			// Act.
			got, ok := ParseWorkspaceLogName(tc.name)

			// Assert.
			if ok {
				t.Fatalf("ParseWorkspaceLogName(%q) = %+v, want it refused", tc.name, got)
			}
		})
	}
}

func TestOnlyEmacssFilesAreNotWrittenByTheDaemon(t *testing.T) {
	cases := []struct {
		runtime string
		want    bool
	}{{"daemon", true}, {"shim", true}, {"webapp", true}, {"sidecar", true}, {"emacs", false}}
	for _, tc := range cases {
		t.Run(tc.runtime, func(t *testing.T) {
			// Act / Assert.
			if got := (WorkspaceLogName{Runtime: tc.runtime}).WrittenByDaemon(); got != tc.want {
				t.Fatalf("WrittenByDaemon = %v, want %v", got, tc.want)
			}
		})
	}
}
