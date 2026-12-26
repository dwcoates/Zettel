package prompthandler

import (
	"fmt"

	"zettel/daemon/internal/state/promptstate"
	zettelv1 "zettel/proto/zettel/v1"
)

// DeliveryOf maps zettel.v1 SubmitPromptRequest.delivery onto the queue's
// delivery. It is the ONE mapping: the rpc's validation, the rpc's body and
// the held-prompt ingress's entry all read a delivery through it, so no two
// of them can disagree about what a value means.
//
// An ABSENT delivery (nil) is the ordinary one. UNSPECIFIED is never sent and
// a value this build does not know is never read as the ordinary delivery --
// a deferred prompt misread would be classified and could interject -- so
// both are errors.
func DeliveryOf(delivery *zettelv1.SubmitPromptDelivery) (promptstate.Delivery, error) {
	if delivery == nil {
		return promptstate.DeliveryOrdinary, nil
	}
	switch *delivery {
	case zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_DEFERRED:
		return promptstate.DeliveryDeferred, nil
	case zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_NOW:
		return promptstate.DeliveryNow, nil
	case zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_UNSPECIFIED:
		return 0, fmt.Errorf("a delivery, when set, is never UNSPECIFIED: the ordinary delivery is an absent field")
	default:
		return 0, fmt.Errorf("delivery %d is not a delivery this daemon honors", int32(*delivery))
	}
}

// DeliveryToWire is DeliveryOf's inverse, for a submission one daemon forwards
// to another: the ordinary delivery is the absent field. A delivery with no
// spelling there is an error.
func DeliveryToWire(delivery promptstate.Delivery) (*zettelv1.SubmitPromptDelivery, error) {
	switch delivery {
	case promptstate.DeliveryOrdinary:
		return nil, nil
	case promptstate.DeliveryDeferred:
		return zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_DEFERRED.Enum(), nil
	case promptstate.DeliveryNow:
		return zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_NOW.Enum(), nil
	}
	return nil, fmt.Errorf("delivery %d has no spelling on the wire", int(delivery))
}
