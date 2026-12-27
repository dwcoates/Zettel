package sessionwatcher

import (
	"zettel/daemon/internal/sessionapi"
)

type (
	Held     = sessionapi.Held
	Pointers = sessionapi.Pointers
)

var (
	ErrWatcherClosed = sessionapi.ErrWatcherClosed
)

type (
	AdoptedTurn      = sessionapi.AdoptedTurn
	AskKind          = sessionapi.AskKind
	Departure        = sessionapi.Departure
	DepartureCause   = sessionapi.DepartureCause
	HostNotification = sessionapi.HostNotification
	LiveWorkSet      = sessionapi.LiveWorkSet
	NotificationKind = sessionapi.NotificationKind
	OpenTurn         = sessionapi.OpenTurn
	Opening          = sessionapi.Opening
	ShimLive         = sessionapi.ShimLive
)

const (
	AskKindPermission               = sessionapi.AskKindPermission
	AskKindQuestion                 = sessionapi.AskKindQuestion
	DepartureClosed                 = sessionapi.DepartureClosed
	DepartureLinkDead               = sessionapi.DepartureLinkDead
	DepartureNotTakenUp             = sessionapi.DepartureNotTakenUp
	NameAgent                       = sessionapi.NameAgent
	NameMonitor                     = sessionapi.NameMonitor
	NamePending                     = sessionapi.NamePending
	NameShell                       = sessionapi.NameShell
	NotificationAgentAddressed      = sessionapi.NotificationAgentAddressed
	NotificationPermissionRequested = sessionapi.NotificationPermissionRequested
	NotificationQuestionAsked       = sessionapi.NotificationQuestionAsked
)

var (
	ErrClosedBeforeTurn         = sessionapi.ErrClosedBeforeTurn
	PageAgent                   = sessionapi.PageAgent
	PlaceOf                     = sessionapi.PlaceOf
	ResumeFrom                  = sessionapi.ResumeFrom
	SpawnCreatedAgent           = sessionapi.SpawnCreatedAgent
	SubagentUpdateNamesItsAgent = sessionapi.SubagentUpdateNamesItsAgent
	TranscriptSelected          = sessionapi.TranscriptSelected
	WorkspaceOpened             = sessionapi.WorkspaceOpened
	errUndecidedOpening         = sessionapi.ErrUndecidedOpening
)

type (
	Session = sessionapi.WatchStart
)
