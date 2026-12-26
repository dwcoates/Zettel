// Package wififake is a scripted mode controller for tests of the
// persistent-wifi service's server and of its client. It is apart from
// wififixture, which imports the server, so the server's own tests can take it
// without an import cycle.
package wififake

import (
	"context"
	"slices"
	"sync"

	persistentwifiv1 "zettel/proto/persistentwifi/v1"

	"zettel/shared/publish"
	"zettel/shared/wifiapi"
)

// Controller answers every Update with Response and records each request.
type Controller struct {
	Response *persistentwifiv1.UpdatePersistentWifiModeResponse

	mu       sync.Mutex
	topic    publish.Topic[*persistentwifiv1.PersistentWifiState]
	requests []*persistentwifiv1.UpdatePersistentWifiModeRequest
}

// Update records the request.
func (f *Controller) Update(_ context.Context, update wifiapi.ValidUpdate) *persistentwifiv1.UpdatePersistentWifiModeResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, update.Request())
	return f.Response
}

// Topic is the standing a test publishes.
func (f *Controller) Topic() *publish.Topic[*persistentwifiv1.PersistentWifiState] {
	return &f.topic
}

// Requests answers each mode change asked, in order.
func (f *Controller) Requests() []*persistentwifiv1.UpdatePersistentWifiModeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Standing is a joined machine's standing, with the mode on or off.
func Standing(on bool) *persistentwifiv1.PersistentWifiState {
	home := "Home"
	s := &persistentwifiv1.PersistentWifiState{Wifi: &persistentwifiv1.PersistentWifiState_Joined{Joined: &persistentwifiv1.PersistentWifiJoined{NetworkName: &home}}}
	if on {
		s.Mode = &persistentwifiv1.PersistentWifiState_On{On: &persistentwifiv1.PersistentWifiModeOn{}}
	} else {
		s.Mode = &persistentwifiv1.PersistentWifiState_Off{Off: &persistentwifiv1.PersistentWifiModeOff{}}
	}
	return s
}

// TurnOn is the mode change that turns the mode on.
func TurnOn() *persistentwifiv1.UpdatePersistentWifiModeRequest {
	return &persistentwifiv1.UpdatePersistentWifiModeRequest{Action: &persistentwifiv1.UpdatePersistentWifiModeRequest_On{On: &persistentwifiv1.UpdatePersistentWifiModeOn{}}}
}
