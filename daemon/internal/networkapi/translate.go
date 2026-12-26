package networkapi

import (
	"fmt"

	persistentwifiv1 "zettel/proto/persistentwifi/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// RequestToService translates the topbar's mode change into the service's.
func RequestToService(req *zettelv1.UpdatePersistentWifiModeRequest) (*persistentwifiv1.UpdatePersistentWifiModeRequest, error) {
	out := &persistentwifiv1.UpdatePersistentWifiModeRequest{}
	switch a := req.GetAction().(type) {
	case nil:
	case *zettelv1.UpdatePersistentWifiModeRequest_On:
		out.Action = &persistentwifiv1.UpdatePersistentWifiModeRequest_On{On: &persistentwifiv1.UpdatePersistentWifiModeOn{}}
	case *zettelv1.UpdatePersistentWifiModeRequest_Off:
		out.Action = &persistentwifiv1.UpdatePersistentWifiModeRequest_Off{Off: &persistentwifiv1.UpdatePersistentWifiModeOff{}}
	case *zettelv1.UpdatePersistentWifiModeRequest_Toggle:
		out.Action = &persistentwifiv1.UpdatePersistentWifiModeRequest_Toggle{Toggle: &persistentwifiv1.UpdatePersistentWifiModeToggle{}}
	default:
		return nil, fmt.Errorf("wifitranslate: request action %T has no persistentwifi.v1 counterpart", a)
	}
	return out, nil
}
