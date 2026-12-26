package wsm

// Beneath holds a state client under the methods an observer answers in its
// place. A struct that embeds the observer and Beneath is the client again: a
// method the observer has is the observer's, being embedded one level nearer,
// and every other is the client's own. The observer itself names only the
// methods it changes, so its package need not know the whole client.
//
//	type closuresObserved struct {
//		*cachelapse.ClosureObserver
//		wsm.Beneath
//	}
type Beneath struct{ DB }
