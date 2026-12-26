package viewapi

import (
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/daemon/internal/protoarm"
	frontendv1 "zettel/proto/frontend/v1"
)

// FooterStatusName is the status arm's name, for logs and for the render-colors
// footer_status table.
func FooterStatusName(status *frontendv1.FooterStatus) string {
	switch status.GetStatus().(type) {
	case *frontendv1.FooterStatus_Idle:
		return "idle"
	case *frontendv1.FooterStatus_Working:
		return "working"
	case *frontendv1.FooterStatus_Waiting:
		return "waiting"
	case *frontendv1.FooterStatus_Permission:
		return "permission"
	case *frontendv1.FooterStatus_Question:
		return "question"
	case *frontendv1.FooterStatus_Interrupted:
		return "interrupted"
	case *frontendv1.FooterStatus_Merging:
		return "merging"
	case *frontendv1.FooterStatus_Background:
		return "background"
	case *frontendv1.FooterStatus_VendorFault:
		return "vendor_fault"
	case *frontendv1.FooterStatus_NetworkFault:
		return "network_fault"
	case *frontendv1.FooterStatus_Degraded:
		return "degraded"
	case *frontendv1.FooterStatus_TurnFailed:
		return "turn_failed"
	case *frontendv1.FooterStatus_ZettelFault:
		return "zettel_fault"
	case *frontendv1.FooterStatus_Starting:
		return "starting"
	case *frontendv1.FooterStatus_Finishing:
		return "finishing"
	case *frontendv1.FooterStatus_Loading:
		return "loading"
	case *frontendv1.FooterStatus_Updating:
		return "updating"
	case *frontendv1.FooterStatus_MergeFailed:
		return "merge_failed"
	case *frontendv1.FooterStatus_Merged:
		return "merged"
	default:
		return "unset"
	}
}

// FooterSubstatusName names the published arm's substatus by its oneof field, "unset"
// when the arm states no finer step and "none" when the arm has no substatus at
// all. It is read off the descriptor so a substatus added to the contract is
// named without an edit here.
func FooterSubstatusName(status *frontendv1.FooterStatus) string {
	name, _ := FooterStatusStep(status)
	return name
}

// FooterStatusStep walks STATUS to its step: the step's name as substatusName
// answers it, and the step's message when one is set. It is the one walk both
// substatusName and substatusKey read.
func FooterStatusStep(status *frontendv1.FooterStatus) (string, protoreflect.Message) {
	m := status.ProtoReflect()
	armField, ok := protoarm.Set(m, "status")
	if !ok {
		return "none", nil
	}
	arm := m.Get(armField).Message()
	oneof := arm.Descriptor().Oneofs().ByName("substatus")
	if oneof == nil {
		return "none", nil
	}
	field := arm.WhichOneof(oneof)
	if field == nil {
		return "unset", nil
	}
	if field.Message() == nil {
		return string(field.Name()), nil
	}
	return string(field.Name()), arm.Get(field).Message()
}

// StatusWords names a status in plain words, its arm and its substatus when
// it states one: "vendor fault · usage limit", "degraded".
func StatusWords(status *frontendv1.FooterStatus) string {
	words := strings.ReplaceAll(FooterStatusName(status), "_", " ")
	if sub := FooterSubstatusName(status); sub != "none" && sub != "unset" {
		words += " · " + strings.ReplaceAll(sub, "_", " ")
	}
	return words
}
