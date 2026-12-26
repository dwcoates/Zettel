package visibilitystate

// Later answers whichever of H and O holds an idle shim up longer: one held
// while its cause stands outlasts any instant.
func (h ShimHold) Later(o ShimHold) ShimHold {
	switch {
	case h.Indefinite || o.Indefinite:
		return ShimHold{Indefinite: true}
	case o.Until.After(h.Until):
		return o
	default:
		return h
	}
}
