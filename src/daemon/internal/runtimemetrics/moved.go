package runtimemetrics

import (
	"zettel/daemon/internal/metricsapi"
)

type (
	EditorMemory = metricsapi.EditorMemory
	LatencyKind  = metricsapi.LatencyKind
	StallCulprit = metricsapi.StallCulprit
)

const (
	StallFunctionAnonymous       = metricsapi.StallFunctionAnonymous
	StallFunctionOther           = metricsapi.StallFunctionOther
	StallSourceBlocked           = metricsapi.StallSourceBlocked
	StallSourceBoot              = metricsapi.StallSourceBoot
	StallSourceCommand           = metricsapi.StallSourceCommand
	StallSourceCommandHooks      = metricsapi.StallSourceCommandHooks
	StallSourceEditor            = metricsapi.StallSourceEditor
	StallSourceElispReload       = metricsapi.StallSourceElispReload
	StallSourceFrame             = metricsapi.StallSourceFrame
	StallSourceGarbageCollection = metricsapi.StallSourceGarbageCollection
	StallSourceInputProbe        = metricsapi.StallSourceInputProbe
	StallSourceNative            = metricsapi.StallSourceNative
	StallSourceObserver          = metricsapi.StallSourceObserver
	StallSourceProcessFilter     = metricsapi.StallSourceProcessFilter
	StallSourceProcessOutput     = metricsapi.StallSourceProcessOutput
	StallSourceProcessSentinel   = metricsapi.StallSourceProcessSentinel
	StallSourceRedisplay         = metricsapi.StallSourceRedisplay
	StallSourceRendering         = metricsapi.StallSourceRendering
	StallSourceStallRecord       = metricsapi.StallSourceStallRecord
	StallSourceStallReport       = metricsapi.StallSourceStallReport
	StallSourceStream            = metricsapi.StallSourceStream
	StallSourceTimer             = metricsapi.StallSourceTimer
	StallSourceUnary             = metricsapi.StallSourceUnary
	StallSourceUnattributed      = metricsapi.StallSourceUnattributed
	StallSourceUnknown           = metricsapi.StallSourceUnknown
)

var (
	EditorKinds             = metricsapi.EditorKinds
	ErrInvalidLatency       = metricsapi.ErrInvalidLatency
	ReportedKinds           = metricsapi.ReportedKinds
	ValidateEditorLatency   = metricsapi.ValidateEditorLatency
	ValidateEditorMemory    = metricsapi.ValidateEditorMemory
	ValidateEditorStall     = metricsapi.ValidateEditorStall
	ValidateEditorStartup   = metricsapi.ValidateEditorStartup
	ValidatePageStall       = metricsapi.ValidatePageStall
	ValidateReportedLatency = metricsapi.ValidateReportedLatency
	WorkspaceOpen           = metricsapi.WorkspaceOpen
)
